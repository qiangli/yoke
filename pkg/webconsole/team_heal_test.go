//go:build !windows

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestHealFreeAndUnknown(t *testing.T) {
	h, s, cookie, pool := setupTeamTestEnv(t)
	root := t.TempDir()
	bhome := os.Getenv("BASHY_HOME")
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(bhome, "room"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(bhome, "ask"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
	if err := os.MkdirAll(filepath.Join(root, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "esme-stew", Nick: "Esme", Tool: "claude", Model: "secret-model-1"},
		{Name: "gita-rev", Nick: "Gita", Tool: "claude", Model: "secret-model-1"},
		{Name: "opaque-bot", Nick: "Opaque", Tool: "custom-wrapper", Model: "secret-model-1"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
		saved, _ := cat.Agent(a.Name)
		pool.Agents = append(pool.Agents, dispatch.Agent{Name: a.Name, MemberID: saved.ID, Nick: a.Nick, Tool: a.Tool, Model: a.Model, Band: 4})
		if _, err := pool.Bind(ctx, a.Name); err != nil {
			t.Fatal(err)
		}
	}

	oldSteward := currentSteward
	currentSteward = func() string { return "esme-stew" }
	t.Cleanup(func() { currentSteward = oldSteward })

	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	turnEnded := base.Add(10 * time.Minute)

	// 1. Healthy reviewer session whose last turn ended at 12:10, no task, no open message.
	revLog := filepath.Join(root, "gita.log")
	if err := os.WriteFile(revLog, []byte("⏺ Review PASS.\n✻ Cooked for 14s\n❯ \n? for shortcuts\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(revLog, turnEnded, turnEnded); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{
		ID:      "gita-rev",
		Member:  "gita-rev",
		Nick:    "Gita",
		Tool:    "claude",
		Mode:    "session",
		PID:     os.Getpid(),
		CtlSock: filepath.Join(root, "gita.sock"),
		LogPath: revLog,
		Joined:  base.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave("gita-rev") })

	// 2. Session whose tool gives no real turn signal -> "unknown", never "free" and never a fault.
	unkLog := filepath.Join(root, "opaque.log")
	if err := os.WriteFile(unkLog, []byte("custom wrapper banner\nready\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(unkLog, turnEnded, turnEnded); err != nil {
		t.Fatal(err)
	}
	if err := room.Join(room.Card{
		ID:      "opaque-bot",
		Member:  "opaque-bot",
		Nick:    "Opaque",
		Tool:    "custom-wrapper",
		Mode:    "session",
		PID:     os.Getpid(),
		CtlSock: filepath.Join(root, "opaque.sock"),
		LogPath: unkLog,
		Joined:  base.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave("opaque-bot") })

	// Before 20m (at 12:25, 15m after turn end): reviewer is not yet free; opaque is unknown.
	if err := HealSweep(ctx, turnEnded.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	posts, _, _, err := bus.Unseen("esme-stew", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 0 {
		t.Fatalf("notified steward before 20m threshold: %+v", posts)
	}

	// Past 20m (at 12:31, 21m after turn end): reviewer becomes free and steward is told once.
	nowFree := turnEnded.Add(21 * time.Minute)
	if err := HealSweep(ctx, nowFree); err != nil {
		t.Fatal(err)
	}
	posts, _, _, err = bus.Unseen("esme-stew", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 1 {
		t.Fatalf("want 1 free notice to steward, got %d: %+v", len(posts), posts)
	}
	if err := bus.MarkSeen("esme-stew", posts[0].Seq); err != nil {
		t.Fatal(err)
	}

	// Second sweep in the same free period sends no duplicate notice.
	if err := HealSweep(ctx, turnEnded.Add(22*time.Minute)); err != nil {
		t.Fatal(err)
	}
	posts, _, _, err = bus.Unseen("esme-stew", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(posts) != 0 {
		t.Fatalf("duplicate free notice sent: %+v", posts)
	}

	// Team API shows Gita as "free" with free_since = turnEnded, and Opaque as "unknown" (never "free" or "quiet").
	rec := teamReq(h, http.MethodGet, "/api/team", "127.0.0.1:22751", "", "", cookie, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/team status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Members []teamMemberView `json:"members"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	states := map[string]teamMemberView{}
	for _, m := range payload.Members {
		states[m.Name] = m
	}
	if states["gita-rev"].State != "free" || !states["gita-rev"].FreeSince.Equal(turnEnded) {
		t.Fatalf("gita-rev on Team = %+v, want state=free free_since=%s", states["gita-rev"], turnEnded)
	}
	if states["opaque-bot"].State != "unknown" || !states["opaque-bot"].FreeSince.IsZero() {
		t.Fatalf("opaque-bot on Team = %+v, want state=unknown with zero free_since", states["opaque-bot"])
	}

	// Neither free nor unknown surfaces as a fault in Needs you.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22751/api/sprint/needs", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "127.0.0.1:22751"
	req.AddCookie(cookie)
	waits := s.visibleWaits(req, nowFree, nil)
	if len(waits) != 0 {
		t.Fatalf("expected 0 fault waits for free/unknown sessions, got %+v", waits)
	}

	// `team status --json` state carries last_heal.
	runState, err := teamrun.Load()
	if err != nil {
		t.Fatal(err)
	}
	if runState.LastHeal == nil || runState.LastHeal.Action != "free" || runState.LastHeal.Member != "gita-rev" {
		t.Fatalf("teamrun LastHeal = %+v", runState.LastHeal)
	}

	// General off switch stops subsequent sweeps from acting.
	off := false
	if _, err := teamrun.SetHealSetting(&off, "", nil); err != nil {
		t.Fatal(err)
	}
	stepsBefore, _ := teamrun.ReadHealSteps()
	if err := HealSweep(ctx, turnEnded.Add(45*time.Minute)); err != nil {
		t.Fatal(err)
	}
	stepsAfter, _ := teamrun.ReadHealSteps()
	if len(stepsAfter) != len(stepsBefore) {
		t.Fatalf("heal off switch did not stop sweep: before=%d after=%d", len(stepsBefore), len(stepsAfter))
	}
}
