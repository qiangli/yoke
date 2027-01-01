// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/weave"
)

const teamHost, teamOrigin = "127.0.0.1:8080", "http://127.0.0.1:8080"

type teamStewardHost struct {
	status meet.StewardStatus
	start  meet.StewardStartRequest
}

func (h *teamStewardHost) Status(context.Context) (meet.StewardStatus, error) { return h.status, nil }
func (h *teamStewardHost) Start(_ context.Context, r meet.StewardStartRequest, _ string) (string, error) {
	h.start = r
	return "ok", nil
}
func (h *teamStewardHost) Stop(context.Context, string) (string, error) { return "", nil }

type teamRolesEnv struct {
	h       http.Handler
	s       *server
	owner   *http.Cookie
	pool    *agentpool.Pool
	steward *teamStewardHost
	handed  []string
}

// setupTeamRoles has a team of two, one open sprint and no steward.
func setupTeamRoles(t *testing.T) *teamRolesEnv {
	t.Helper()
	e := &teamRolesEnv{}
	e.h, e.s, e.owner, e.pool = setupTeamTestEnv(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	for _, name := range []string{"yara-tm", "silas-tm"} {
		if _, err := e.pool.Bind(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	seats, handoff, review, host := role.SprintSeats, teamHandoffSprint, teamSprintReview, meet.StewardHost
	t.Cleanup(func() {
		role.SprintSeats, teamHandoffSprint, teamSprintReview, meet.StewardHost = seats, handoff, review, host
	})
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 12, Open: true, Title: "Private garden plan", Liveness: role.LivenessVacant}}, nil
	}
	teamSprintReview = func(int64) (string, string, error) { return "silas-tm", "silas-tm", nil }
	teamHandoffSprint = func(_ context.Context, _ func(context.Context) (*agentpool.Pool, error), owner string, sprint int64, member string) error {
		e.handed = append(e.handed, owner+" "+member)
		return nil
	}
	e.steward = &teamStewardHost{status: meet.StewardStatus{Epoch: 4, Agents: []meet.StewardAgentOption{{Name: "yara-tm"}}}}
	meet.StewardHost = e.steward
	return e
}

func (e *teamRolesEnv) get(t *testing.T, path string, cookie *http.Cookie, out any) int {
	t.Helper()
	w := teamReq(e.h, http.MethodGet, path, teamHost, teamOrigin, "", cookie, false)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v %s", path, err, w.Body.String())
		}
	}
	return w.Code
}

func (e *teamRolesEnv) change(body string, cookie *http.Cookie) (int, string) {
	w := teamReq(e.h, http.MethodPost, "/api/team/role", teamHost, teamOrigin, body, cookie, false)
	return w.Code, w.Body.String()
}

func (e *teamRolesEnv) reason(t *testing.T, roleName, member string) string {
	t.Helper()
	var got struct {
		Options []teamRoleOption `json:"options"`
	}
	if code := e.get(t, "/api/team/role?role="+url.QueryEscape(roleName), e.owner, &got); code != http.StatusOK || len(got.Options) != 2 {
		t.Fatalf("%s: %d %+v", roleName, code, got)
	}
	for _, o := range got.Options {
		if o.Name == member {
			return o.Reason
		}
	}
	t.Fatalf("%s is missing from the choices for %s", member, roleName)
	return ""
}

// audited says whether the record of changes names all of these.
func audited(t *testing.T, parts ...string) bool {
	t.Helper()
	data, err := os.ReadFile(pairAuditPath())
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		ok := strings.Contains(line, "team.role.change")
		for _, p := range parts {
			ok = ok && strings.Contains(line, p)
		}
		if ok {
			return true
		}
	}
	return false
}

func teamPhone(t *testing.T, s *server) *http.Cookie {
	t.Helper()
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	}
	if err := s.pairing.mutate(func(st *pairState) error {
		now := time.Now()
		st.Grant = &grant{ID: "g1", Issued: now, Expires: now.Add(time.Hour)}
		st.Devices = append(st.Devices, device{ID: "phone-1", Grant: "g1", Scope: []string{"today", "team", scopeTeamWrite},
			TeamRead: true, TeamWrite: true, Issued: now, Expires: now.Add(time.Hour)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	tok, err := s.sessions.Mint(deviceSubject(currentOSUser(), "phone-1"))
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: tok}
}

// A-160.
func TestTeamChainRows(t *testing.T) {
	e := setupTeamRoles(t)
	var got struct {
		Chain []teamChainRow `json:"chain"`
	}
	if code := e.get(t, "/api/team", e.owner, &got); code != http.StatusOK || len(got.Chain) != 4 {
		t.Fatalf("%d %+v", code, got)
	}
	for i, want := range []struct {
		role   string
		change bool
	}{{"owner", false}, {"assistant", true}, {"steward", true}, {"conductor:12", true}} {
		if r := got.Chain[i]; r.Role != want.role || r.CanChange != want.change {
			t.Fatalf("row %d: %+v", i, r)
		}
	}
	if got.Chain[0].Name != currentOSUser() || got.Chain[3].SprintTitle != "Private garden plan" {
		t.Fatalf("%+v", got.Chain)
	}
	rows, err := teamChain("sam", true)
	if err != nil || len(rows) != 4 {
		t.Fatal(rows, err)
	}
	for _, r := range rows {
		if r.CanChange || r.SprintTitle != "" || r.Task != "" {
			t.Fatalf("a phone gets %+v", r)
		}
	}
}

// A-161.
func TestTeamChangeAssistant(t *testing.T) {
	e := setupTeamRoles(t)
	if code, body := e.change(`{"role":"assistant","name":"yara-tm"}`, e.owner); code != http.StatusOK || !strings.Contains(body, "your personal assistant") {
		t.Fatal(code, body)
	}
	if holder, _ := team.CurrentAssistant(); holder != "yara-tm" {
		t.Fatalf("assistant = %q", holder)
	}
	data, err := os.ReadFile(filepath.Join(os.Getenv("BASHY_HOME"), "team", "roles.json"))
	if err != nil {
		// The store's own path, wherever it is.
		found, _ := filepath.Glob(filepath.Join(os.Getenv("BASHY_HOME"), "team*"))
		t.Fatalf("%v; found %v", err, found)
	}
	if !strings.Contains(string(data), `"author": "`+currentOSUser()+`"`) && !strings.Contains(string(data), `"author":"`+currentOSUser()+`"`) {
		t.Fatalf("the record does not name who made the change: %s", data)
	}
	if !audited(t, "by="+currentOSUser(), "role=assistant", "member=yara-tm") {
		t.Fatal("the change is not in the record")
	}
	if why := e.reason(t, "assistant", "yara-tm"); why != "Has this role now." {
		t.Fatal(why)
	}
	if code, _ := e.change(`{"role":"assistant","name":"yara-tm"}`, e.owner); code != http.StatusConflict {
		t.Fatal("the current assistant was chosen again", code)
	}
}

// A-162, the page's half.
func TestTeamChangeManager(t *testing.T) {
	e := setupTeamRoles(t)
	if why := e.reason(t, "conductor:12", "silas-tm"); !strings.Contains(why, "Checks this sprint's work") {
		t.Fatal(why)
	}
	if code, body := e.change(`{"role":"conductor:12","name":"silas-tm"}`, e.owner); code != http.StatusConflict || len(e.handed) != 0 {
		t.Fatal(code, body, e.handed)
	}
	if why := e.reason(t, "conductor:12", "yara-tm"); why != "" {
		t.Fatal(why)
	}
	if code, body := e.change(`{"role":"conductor:12","name":"yara-tm"}`, e.owner); code != http.StatusOK || !strings.Contains(body, "takes over Sprint 12") ||
		len(e.handed) != 1 || e.handed[0] != currentOSUser()+" yara-tm" || !audited(t, "role=conductor:12", "member=yara-tm") {
		t.Fatal(code, body, e.handed)
	}
	leased, err := e.pool.Lease(t.Context(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Write notes"})
	if err != nil {
		t.Fatal(err)
	}
	if why := e.reason(t, "conductor:12", "yara-tm"); why != "Busy with other work: Write notes. End its work under Members first, or wait until it finishes." {
		t.Fatal(why)
	}
	teamSprintReview = func(int64) (string, string, error) { return "", "", weave.ErrSprintNoReviewer }
	if code, body := e.change(`{"role":"conductor:12","name":"yara-tm"}`, e.owner); code != http.StatusConflict || !strings.Contains(body, "No independent reviewer is available") {
		t.Fatal(code, body)
	}
	teamSprintReview = func(int64) (string, string, error) { return "silas-tm", "silas-tm", nil }
	if err := e.pool.Release(t.Context(), leased.Lease); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		err  error
		code int
		want string
	}{
		{fmt.Errorf("%w but steer failed", weave.ErrHandoffRecorded), http.StatusOK, "is now the manager of Sprint 12 but did not get the message"},
		{weave.ErrSprintManagerChanged, http.StatusConflict, "another manager in the meantime"},
		{weave.ErrCoordinatorManager, http.StatusConflict, "Choose another member"},
		{fmt.Errorf("member yara-tm is already leased as sess-1"), http.StatusConflict, "End its work under Members first"},
	} {
		teamHandoffSprint = func(context.Context, func(context.Context) (*agentpool.Pool, error), string, int64, string) error {
			return tc.err
		}
		if code, body := e.change(`{"role":"conductor:12","name":"yara-tm"}`, e.owner); code != tc.code || !strings.Contains(body, tc.want) {
			t.Fatal(code, body)
		}
	}
	if code, _ := e.change(`{"role":"conductor:99","name":"yara-tm"}`, e.owner); code != http.StatusNotFound || len(e.handed) != 1 {
		t.Fatal(code, e.handed)
	}
}

// A-163, the page's half.
func TestTeamChangeSteward(t *testing.T) {
	e := setupTeamRoles(t)
	var got struct{ Confirm string }
	if code := e.get(t, "/api/team/role?role=steward", e.owner, &got); code != http.StatusOK || got.Confirm != "4" {
		t.Fatal(code, got)
	}
	for answer, want := range map[string]string{
		"":                         "Not strong enough",
		meet.StewardMemberNotReady: "not installed",
		meet.StewardMemberNoQuota:  "limit is used up",
		meet.StewardMemberOK:       "",
	} {
		e.steward.status.Members = map[string]string{"yara-tm": meet.StewardMemberOK}
		if answer != "" {
			e.steward.status.Members["silas-tm"] = answer
		}
		if why := e.reason(t, "steward", "silas-tm"); !strings.Contains(why, want) || (why == "") != (want == "") {
			t.Fatalf("%q: %q", answer, why)
		}
	}
	e.steward.status.Members = nil
	if why := e.reason(t, "steward", "silas-tm"); why != "Cannot run as steward here." {
		t.Fatal(why)
	}
	for _, body := range []string{`{"role":"steward","name":"yara-tm"}`, `{"role":"steward","name":"yara-tm","confirm":"5"}`, `{"role":"steward","name":"silas-tm","confirm":"4"}`} {
		if code, answer := e.change(body, e.owner); code < 400 || e.steward.start.Agent != "" {
			t.Fatal(body, code, answer)
		}
	}
	if code, body := e.change(`{"role":"steward","name":"yara-tm","confirm":"4"}`, e.owner); code != http.StatusOK || e.steward.start.Agent != "yara-tm" || e.steward.start.Confirm != "4" || e.steward.start.Auto {
		t.Fatal(code, body, e.steward.start)
	}
	e.steward.status.Running, e.steward.status.Agent = true, "other"
	if e.get(t, "/api/team/role?role=steward", e.owner, &got); got.Confirm != "" {
		t.Fatal("a handover asks for a number")
	}
}

// A-164.
func TestTeamChangeRefusals(t *testing.T) {
	e := setupTeamRoles(t)
	phone := teamPhone(t, e.s)
	body := `{"role":"assistant","name":"yara-tm"}`
	for name, do := range map[string]func(method, body string) int{
		"phone": func(m, b string) int {
			return teamReq(e.h, m, "/api/team/role?role=assistant", teamHost, teamOrigin, b, phone, false).Code
		},
		"relayed": func(m, b string) int {
			return teamReq(e.h, m, "/api/team/role?role=assistant", teamHost, teamOrigin, b, e.owner, true).Code
		},
		"website": func(m, b string) int {
			return teamReq(e.h, m, "/api/team/role?role=assistant", teamHost, "https://evil.example", b, e.owner, false).Code
		},
		"other name": func(m, b string) int {
			return teamReq(e.h, m, "/api/team/role?role=assistant", "rebind.evil:8080", "http://rebind.evil:8080", b, e.owner, false).Code
		},
		"signed out": func(m, b string) int {
			return teamReq(e.h, m, "/api/team/role?role=assistant", teamHost, teamOrigin, b, nil, false).Code
		},
	} {
		if code := do(http.MethodPost, body); code != http.StatusForbidden {
			t.Errorf("%s changed a role: %d", name, code)
		}
		if code := do(http.MethodGet, ""); code != http.StatusForbidden {
			t.Errorf("%s read the choices: %d", name, code)
		}
	}
	for _, bad := range []string{`{}`, `{"role":"owner","name":"yara-tm"}`, `{"role":"assistant","name":"stranger"}`, `{"role":"assistant","name":"yara-tm","x":1}`} {
		if code, answer := e.change(bad, e.owner); code < 400 {
			t.Errorf("%s: %d %s", bad, code, answer)
		}
	}
	if holder, _ := team.CurrentAssistant(); holder != "" || len(e.handed) != 0 || e.steward.start.Agent != "" || audited(t) {
		t.Fatalf("a refused request changed something: %q %v", holder, e.handed)
	}
}

func TestTeamStewardKeptNumber(t *testing.T) {
	for _, holder := range []string{"session-legacy", "yara-tm"} {
		t.Run(holder, func(t *testing.T) {
			e := setupTeamRoles(t)
			st := &e.steward.status
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{"seat_kept":true,"authority":{"holder":{"name":%q},"epoch":4}}`, holder)), st); err != nil {
				t.Fatal(err)
			}
			var got struct {
				Confirm string
				Options []teamRoleOption
			}
			if code := e.get(t, "/api/team/role?role=steward", e.owner, &got); code != http.StatusOK || got.Confirm != "4" {
				t.Fatal(code, got)
			}
			found := false
			for _, o := range got.Options {
				if o.Name == "yara-tm" {
					found = true
					if o.Reuse != (holder == o.Name) {
						t.Fatal(o)
					}
				}
			}
			if !found {
				t.Fatal("missing choice")
			}
			code, body := e.change(`{"role":"steward","name":"yara-tm"}`, e.owner)
			if (code == http.StatusOK) != (holder == "yara-tm") {
				t.Fatal(code, body)
			}
		})
	}
}

func TestTeamChangeOneShot(t *testing.T) {
	e := setupTeamRoles(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	e.steward.status.Members = map[string]string{"yara-tm": meet.StewardMemberOK}
	join := func(id, mode string) {
		t.Helper()
		if err := room.Join(room.Card{ID: id, Member: "yara-tm", Nick: "yara-tm", PID: os.Getpid(), Mode: mode}); err != nil {
			t.Fatal(err)
		}
	}
	join("oneshot-worker", "oneshot")
	for _, role := range []string{"assistant", "conductor:12"} {
		if why := e.reason(t, role, "yara-tm"); !strings.Contains(why, "cannot take messages") {
			t.Errorf("%s: %q", role, why)
		}
		if code, body := e.change(fmt.Sprintf(`{"role":%q,"name":"yara-tm","confirm":"4"}`, role), e.owner); code != http.StatusConflict || !strings.Contains(body, "cannot take messages") {
			t.Errorf("%s: %d %s", role, code, body)
		}
	}
	if len(e.handed) > 0 || e.steward.start.Agent != "" {
		t.Fatal("dispatched a refused role")
	}
	if why := e.reason(t, "steward", "yara-tm"); why != "" {
		t.Fatalf("steward start blocked: %s", why)
	}
	if code, body := e.change(`{"role":"steward","name":"yara-tm","confirm":"4"}`, e.owner); code != http.StatusOK || e.steward.start.Agent != "yara-tm" {
		t.Fatalf("steward start: %d %s", code, body)
	}
	join("live-fern", "interactive")
	if why := e.reason(t, "conductor:12", "yara-tm"); why != "" {
		t.Fatalf("interactive session blocked: %s", why)
	}
}

func TestTeamChangeBusyWarning(t *testing.T) {
	e := setupTeamRoles(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	e.steward.status.Members = map[string]string{"yara-tm": meet.StewardMemberOK, "silas-tm": meet.StewardMemberOK}
	option := func(roleName, member string) teamRoleOption {
		t.Helper()
		var got struct {
			Options []teamRoleOption `json:"options"`
		}
		if code := e.get(t, "/api/team/role?role="+url.QueryEscape(roleName), e.owner, &got); code != http.StatusOK {
			t.Fatalf("%s: %d", roleName, code)
		}
		for _, o := range got.Options {
			if o.Name == member {
				return o
			}
		}
		t.Fatalf("%s missing for %s", member, roleName)
		return teamRoleOption{}
	}

	leased, err := e.pool.Lease(t.Context(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Write notes"})
	if err != nil {
		t.Fatal(err)
	}
	// A pool-leased member cannot be handed a sprint by HandoffFromConsole, so
	// manager keeps the refusal and tells the owner what to do.
	if o := option("conductor:12", "yara-tm"); o.Warning != "" || o.Reason != "Busy with other work: Write notes. End its work under Members first, or wait until it finishes." {
		t.Fatalf("leased manager option = %+v", o)
	}
	if code, body := e.change(`{"role":"conductor:12","name":"yara-tm"}`, e.owner); code != http.StatusConflict || !strings.Contains(body, "End its work under Members first") {
		t.Fatalf("leased manager change: %d %s", code, body)
	}
	// Assistant and steward can still choose a busy member after a plain warning
	// that names its current work.
	for _, roleName := range []string{"assistant", "steward"} {
		if o := option(roleName, "yara-tm"); o.Reason != "" || o.Warning != "Currently working on Write notes." {
			t.Fatalf("%s option = %+v", roleName, o)
		}
	}
	if code, body := e.change(`{"role":"assistant","name":"yara-tm"}`, e.owner); code != http.StatusOK {
		t.Fatalf("busy assistant change: %d %s", code, body)
	}
	if code, body := e.change(`{"role":"steward","name":"yara-tm","confirm":"4"}`, e.owner); code != http.StatusOK {
		t.Fatalf("busy steward change: %d %s", code, body)
	}
	if err := e.pool.Release(t.Context(), leased.Lease); err != nil {
		t.Fatal(err)
	}

	// An idle open chat session carries no busy warning.
	if err := room.Join(room.Card{ID: "live-idle", Member: "yara-tm", Nick: "Yara", PID: os.Getpid(), Mode: "interactive"}); err != nil {
		t.Fatal(err)
	}
	if o := option("conductor:12", "yara-tm"); o.Reason != "" || o.Warning != "" {
		t.Fatalf("idle live option = %+v", o)
	}
	room.Leave("live-idle")

	// A non-leased live session actively working on a task can take a sprint
	// with a plain warning naming its current work.
	logPath := filepath.Join(t.TempDir(), "live.log")
	if err := os.WriteFile(logPath, []byte("working"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{ID: "live-busy", Member: "yara-tm", Nick: "Yara", PID: os.Getpid(), Mode: "interactive", Task: "Check garden", LogPath: logPath}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave("live-busy") })
	if o := option("conductor:12", "yara-tm"); o.Reason != "" || o.Warning != "Currently working on Check garden." {
		t.Fatalf("live busy manager option = %+v", o)
	}
	if code, body := e.change(`{"role":"conductor:12","name":"yara-tm"}`, e.owner); code != http.StatusOK {
		t.Fatalf("live busy manager change: %d %s", code, body)
	}
}
