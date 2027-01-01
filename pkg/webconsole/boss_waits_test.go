//go:build !windows

package webconsole

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
)

type wcStewardVerifier struct{}

func (wcStewardVerifier) Name() string { return "wc-test-verifier" }
func (wcStewardVerifier) VerifyCapability(_ context.Context, _ steward.Capability) (steward.Attestation, error) {
	return steward.Attestation{Verifier: "wc-test-verifier", Channel: "test", Grade: steward.GradeVerified, Approved: true, At: time.Now().UTC()}, nil
}

// c6da00c708d7: /api/team keeps the running steward occupied but idle without a task
// when the seat is held by a session id and session.json matches its live epoch.
func TestTeamPageRunningStewardSession(t *testing.T) {
	h, _, cookie, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	stewDir := filepath.Join(os.Getenv("BASHY_HOME"), "steward")
	t.Setenv("BASHY_STEWARD_DIR", stewDir)
	t.Setenv("BASHY_HOST_ID", "team-page-steward-test-host")

	st, err := steward.Open(stewDir, steward.WithVerifier(wcStewardVerifier{}), steward.WithRegistryRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	holder := principal.Ref{Kind: principal.KindAgent, Name: "session-window-42"}
	now := time.Now().UTC()
	grant, err := st.Authorize(context.Background(), steward.GrantRequest{
		Action: steward.ActionClaim, Grantee: holder, Actor: "test-owner", Reason: "test", Attended: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	view, err := st.Claim(context.Background(), holder, steward.SeatRequest{
		Intent: "steward window start", GrantID: grant.ID, Attended: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	sessBytes, _ := json.Marshal(map[string]any{
		"schema_version": "bashy-steward-session-v1",
		"agent":          "yara-tm",
		"supervisor_pid": os.Getpid(),
		"epoch":          view.Authority.Epoch,
		"seat_held":      true,
	})
	if err := os.WriteFile(filepath.Join(stewDir, "session.json"), sessBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	// Verify defaultStewardMember resolves yara-tm against the real journal & session.json.
	if got := team.RunningSteward(); got != "yara-tm" {
		t.Fatalf("team.RunningSteward() = %q, want yara-tm", got)
	}
	// Provide a live room session and reporting view using the resolved running steward
	// (without touching the host's real OS steward registry).
	if err := room.Join(room.Card{ID: "steward-live-card", Member: "yara-tm", Mode: "interactive", PID: os.Getpid(), Joined: now.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave("steward-live-card") })
	oldRep := teamReporting
	teamReporting = func() ([]team.ReportLine, error) {
		stew := team.RunningSteward()
		return []team.ReportLine{
			{Role: "owner", Kind: "owner"},
			{Role: "assistant", Kind: "assistant", ReportsTo: "owner"},
			{Role: "steward", Kind: "steward", ReportsTo: "assistant", Member: stew, Name: "Yara", Running: stew != ""},
		}, nil
	}
	t.Cleanup(func() { teamReporting = oldRep })

	w := teamReq(h, http.MethodGet, "/api/team", teamHost, teamOrigin, "", cookie, false)
	if w.Code != http.StatusOK {
		t.Fatalf("/api/team: %d %s", w.Code, w.Body.String())
	}
	var got struct {
		Chain   []teamChainRow   `json:"chain"`
		Members []teamMemberView `json:"members"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var stewRow *teamChainRow
	for i := range got.Chain {
		if got.Chain[i].Role == "steward" {
			stewRow = &got.Chain[i]
			break
		}
	}
	if stewRow == nil || stewRow.Member != "yara-tm" || !stewRow.Running || strings.Contains(stewRow.Name, "outside your team") {
		t.Fatalf("steward chain row = %+v, want member=yara-tm running=true", stewRow)
	}
	var yara *teamMemberView
	for i := range got.Members {
		if got.Members[i].Name == "yara-tm" {
			yara = &got.Members[i]
			break
		}
	}
	if yara == nil || !yara.Working || yara.State != "idle" {
		t.Fatalf("yara member view = %+v, want working=true state=idle", yara)
	}
}

func isolateBossFleet(t *testing.T) {
	t.Helper()
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	// A per-kind directory takes precedence over the fleet directory.
	t.Setenv("BASHY_AGENTS_DIR", "")
	t.Setenv("BASHY_AGENTS_PATH", "")
}

func TestAssistantNicknameStaysInItsFleet(t *testing.T) {
	// The first store resolves a nickname. The second uses the same
	// spelling as a literal member ID and must not pick the first agent.
	for _, want := range []string{"boss-own", "fern"} {
		t.Setenv("BASHY_HOME", t.TempDir())
		isolateBossFleet(t)
		if want == "boss-own" {
			a := fleet.Agent{Name: "boss-own", Nick: "Fern", Tool: "claude", Model: "m1"}
			if err := fleet.New().SaveAgent(a); err != nil {
				t.Fatal(err)
			}
		}
		liveChatFixture(t, "fern")
		if got, _ := team.CurrentAssistant(); got != want {
			t.Fatalf("assistant holder = %q, want %q", got, want)
		}
	}
}

// 1e3279665e1b: sprint waits stay off individual board/desktop even with nobody
// above running; multiple unwatched agents collapse to ONE aggregate entry;
// owner-opened unsprinted sessions go to running steward then running assistant;
// permission and sign-in always reach the owner.
func TestTodayWaitBossRuleAndAggregate(t *testing.T) {
	isolateBossFleet(t)
	isolateNeedsStore(t)
	h, s, cookie := newTodayChatTestServer(t)
	oldStill, oldAsst, oldStew := waitStillFor, currentAssistant, currentSteward
	waitStillFor = 0
	t.Cleanup(func() {
		waitStillFor, currentAssistant, currentSteward = oldStill, oldAsst, oldStew
	})

	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "boss-w1", Nick: "Wren", Tool: "claude", Model: "m1"},
		{Name: "boss-w2", Nick: "Lark", Tool: "claude", Model: "m1"},
		{Name: "boss-own", Nick: "Fern", Tool: "claude", Model: "m1"},
		{Name: "boss-stew", Nick: "Greta", Tool: "claude", Model: "m1"},
		{Name: "boss-asst", Nick: "Rilke", Tool: "claude", Model: "m1"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	mkCard := func(id, member string, sprint int64, screen string) string {
		t.Helper()
		p := filepath.Join(dir, id+".screen")
		if err := os.WriteFile(p, []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
		card := room.Card{
			ID: id, Mode: "interactive", Tool: "claude", PID: os.Getpid(),
			CtlSock: filepath.Join(dir, id+".ctl"), LogPath: p, Cols: 80, Rows: 24,
			Caps: []string{room.CapKeyboardControl}, Member: member, Sprint: sprint,
		}
		if err := room.Join(card); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(id) })
		return p
	}

	srv := httptest.NewServer(h)
	defer srv.Close()
	getNeeds := func() string {
		t.Helper()
		req, _ := http.NewRequest("GET", srv.URL+"/api/sprint/needs", nil)
		req.AddCookie(cookie)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	getBoard := func() string {
		t.Helper()
		s.boards.mu.Lock()
		s.boards.board, s.boards.at = fakeBoard(t), time.Now()
		s.boards.mu.Unlock()
		req, _ := http.NewRequest("GET", srv.URL+"/api/sprint", nil)
		req.AddCookie(cookie)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}

	// Two sprint members waiting, nobody above runs:
	// - No individual waits on board, count is 1 (ONE aggregate entry, not 2)
	// - No desktop notices for sprint members.
	currentSteward = func() string { return "" }
	currentAssistant = func() (string, string) { return "", "" }
	w1Screen := mkCard("sprint-w1", "boss-w1", 7, "Continue? (y/n)")
	mkCard("sprint-w2", "boss-w2", 7, "Choose a model:\n❯ 1. Alpha\n  2. Beta\n")

	if got := getNeeds(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("two unwatched sprint members: want count 1 aggregate, got %s", got)
	}
	if board := getBoard(); strings.Contains(board, "Wren waits") || strings.Contains(board, "Lark waits") || !strings.Contains(board, `"wait_kind":"unwatched"`) {
		t.Fatalf("board should contain one aggregate entry and no individual sprint waits: %s", board)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 0 {
		t.Fatalf("sprint members with nobody running above must produce 0 desktop notices, got %+v", qs)
	}

	// Owner-opened unsprinted session joins too (still nobody above runs):
	// STILL ONE aggregate entry in total, not 2 or 3.
	ownScreen := mkCard("owner-sess", "boss-own", 0, "Continue? (y/n)")
	if got := getNeeds(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("three unwatched agents: want count 1 aggregate in total, got %s", got)
	}

	// Now a running steward appears (no room card needed, live via session record hook):
	// ALL ordinary waits (sprint AND owner-opened unsprinted) disappear completely!
	currentSteward = func() string { return "boss-stew" }
	if got := getNeeds(); !strings.Contains(got, `"count":0`) {
		t.Fatalf("running steward watches sprint + owner-opened sessions: want count 0, got %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 0 {
		t.Fatalf("running steward: want 0 desktop notices, got %+v", qs)
	}

	// Permission on a sprint member STILL reaches the owner immediately, even with running steward.
	if err := os.WriteFile(w1Screen, []byte("Do you want to run this command?\n❯ 1. Allow once\n  2. Always allow\n  3. No\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := getNeeds(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("permission under running steward must reach owner: %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 1 {
		t.Fatalf("permission desktop notice missing: %+v", qs)
	}

	// Sign-in on owner-opened session ALSO reaches the owner, even with running assistant and no steward.
	if err := os.WriteFile(w1Screen, []byte("working\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	currentSteward = func() string { return "" }
	currentAssistant = func() (string, string) { return "boss-asst", "Rilke" }
	mkCard("asst-sess", "boss-asst", 0, "working\n")
	if got := getNeeds(); !strings.Contains(got, `"count":0`) {
		t.Fatalf("running assistant watches sprint + owner-opened sessions: want count 0, got %s", got)
	}
	if err := os.WriteFile(ownScreen, []byte("Enter your API key: "), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := getNeeds(); !strings.Contains(got, `"count":1`) {
		t.Fatalf("sign-in under running assistant must reach owner: %s", got)
	}
	if qs := s.openQuestions(time.Now()); len(qs) != 1 {
		t.Fatalf("sign-in desktop notice missing: %+v", qs)
	}
}
