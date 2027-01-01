//go:build !windows

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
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

type fakeDialogSocket struct {
	sockPath string
	guard    *agentpty.DialogGuard
	mu       sync.Mutex
	ptyOut   bytes.Buffer
}

func (f *fakeDialogSocket) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ptyOut.Write(p)
}

func (f *fakeDialogSocket) EnterCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Count(f.ptyOut.String(), "\r")
}

func (f *fakeDialogSocket) SetScreen(screen string) {
	f.guard.ObserveScreen("\x1b[2J" + screen)
}

func startFakeDialogSocket(t *testing.T, sockDir string, idx int, initialScreen string) *fakeDialogSocket {
	t.Helper()
	sockPath := filepath.Join(sockDir, fmt.Sprintf("s%d.sock", idx))
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDialogSocket{
		sockPath: sockPath,
		guard:    agentpty.NewDialogGuard(nil),
	}
	if initialScreen != "" {
		f.guard.ObserveScreen(initialScreen)
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = os.Remove(sockPath)
	})
	go f.guard.ServeControlListener(ln, f)
	return f
}

func TestHealStuckGuardsAndSteward(t *testing.T) {
	_, s, cookie, pool := setupTeamTestEnv(t)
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
		{Name: "asst-ora", Nick: "Ora", Tool: "claude", Model: "secret-model-1"},
		{Name: "esme-stew", Nick: "Esme", Tool: "codex", Model: "secret-model-1"},
		{Name: "wait-question", Nick: "Waiter", Tool: "claude", Model: "secret-model-1"},
		{Name: "menu-unknown", Nick: "MenuBot", Tool: "codex", Model: "secret-model-1"},
		{Name: "half-typed", Nick: "Typer", Tool: "codex", Model: "secret-model-1"},
		{Name: "board-only", Nick: "BoardBot", Tool: "codex", Model: "secret-model-1"},
		{Name: "busy-worker", Nick: "Busy", Tool: "codex", Model: "secret-model-1"},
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

	oldSteward, oldAssistant := currentSteward, currentAssistant
	currentSteward = func() string { return "esme-stew" }
	currentAssistant = func() (string, string) { return "asst-ora", "Ora" }
	t.Cleanup(func() {
		currentSteward = oldSteward
		currentAssistant = oldAssistant
	})

	sockDir, err := os.MkdirTemp("", "hl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(sockDir) })
	sockSeq := 0

	base := time.Date(2027, 1, 1, 13, 0, 0, 0, time.UTC)
	makeSession := func(id, tool, mode, task, screen string) (ctl *fakeDialogSocket, logPath string) {
		sockSeq++
		ctl = startFakeDialogSocket(t, sockDir, sockSeq, screen)
		logPath = filepath.Join(root, id+".log")
		if err := os.WriteFile(logPath, []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(logPath, base, base); err != nil {
			t.Fatal(err)
		}
		if err := room.Join(room.Card{
			ID:      id,
			Member:  id,
			Nick:    id,
			Tool:    tool,
			Mode:    mode,
			Task:    task,
			PID:     os.Getpid(),
			CtlSock: ctl.sockPath,
			LogPath: logPath,
			Joined:  base.Format(time.RFC3339),
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { room.Leave(id) })
		return ctl, logPath
	}

	msg1Time := base.Add(1 * time.Minute)
	msg2Time := base.Add(4 * time.Minute)
	line1 := (bus.MessageSender{Name: "mgr-sol"}).SteerLine("check sprint 994")
	line2 := (bus.MessageSender{Name: "mgr-two"}).SteerLine("status please")

	// 1. Steward session with TWO stuck typed deliveries in one input line.
	stewCtl, stewLog := makeSession("esme-stew", "codex", "steward", "",
		"Worked for 20s\r\n› "+line1+" "+line2+"\r\n? for shortcuts\r\n")
	_ = os.Chtimes(stewLog, msg2Time, msg2Time)
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg1Time.Format(time.RFC3339), Actor: "mgr-sol", Target: "esme-stew", Body: "check sprint 994"}); err != nil {
		t.Fatal(err)
	}
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg2Time.Format(time.RFC3339), Actor: "mgr-two", Target: "esme-stew", Body: "status please"}); err != nil {
		t.Fatal(err)
	}

	// 2. Recognized question on screen -> gets NO Enter (Case B).
	waitCtl, _ := makeSession("wait-question", "claude", "session", "Sprint #994",
		"Bash command\r\nDo you want to proceed?\r\n❯ 1. Yes\r\n  2. No\r\nEsc to cancel\r\n")
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg1Time.Format(time.RFC3339), Actor: "mgr-sol", Target: "wait-question", Body: "go on"}); err != nil {
		t.Fatal(err)
	}

	// 3. Unknown menu with highlighted choice (extra status lines keep ParseWait false while looksLikeQuestionForm is true) -> NO Enter, records unknown.
	menuCtl, _ := makeSession("menu-unknown", "codex", "session", "Sprint #994",
		"Select target\r\n› 1. Production\r\n  2. Staging\r\nfooter 1\r\nfooter 2\r\nfooter 3\r\n")
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg1Time.Format(time.RFC3339), Actor: "mgr-sol", Target: "menu-unknown", Body: "deploy"}); err != nil {
		t.Fatal(err)
	}

	// 4. Different or half-typed text in composer -> NO Enter, records unknown.
	halfCtl, _ := makeSession("half-typed", "codex", "session", "Sprint #994",
		"Worked for 10s\r\n› git reset --hard\r\n? for shortcuts\r\n")
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg1Time.Format(time.RFC3339), Actor: "mgr-sol", Target: "half-typed", Body: "check status"}); err != nil {
		t.Fatal(err)
	}

	// 5. Board post alone (no EventSteer) -> NO Enter.
	boardLine := (bus.MessageSender{Name: "mgr-sol"}).SteerLine("board message")
	boardCtl, _ := makeSession("board-only", "codex", "session", "Sprint #994",
		"Worked for 10s\r\n› "+boardLine+"\r\n? for shortcuts\r\n")
	if _, err := bus.PostMessageSeq(bus.Post{At: msg1Time.Format(time.RFC3339), From: "mgr-sol", To: "board-only", Body: "board message"}); err != nil {
		t.Fatal(err)
	}

	// 6. Working agent -> left alone, NO Enter.
	busyCtl, busyLog := makeSession("busy-worker", "codex", "session", "Sprint #994",
		"\x1b[25;3HWorking\x1b[25;11H(0s • \x1b[1mesc\x1b[0m to interrupt)\r\n")
	_ = os.Chtimes(busyLog, msg1Time.Add(2*time.Second), msg1Time.Add(2*time.Second))
	if err := room.Emit(room.Event{Type: room.EventSteer, TS: msg1Time.Format(time.RFC3339), Actor: "mgr-sol", Target: "busy-worker", Body: "keep going"}); err != nil {
		t.Fatal(err)
	}

	// Sweep before 5m (at msg1Time + 4m30s): nobody gets Enter.
	if err := HealSweep(ctx, msg1Time.Add(4*time.Minute+30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := stewCtl.EnterCount(); got != 0 {
		t.Fatalf("steward got Enter before 5m: %d", got)
	}

	// Sweep past 5m (at msg1Time + 5m05s): ONLY steward gets 1 Enter; all five guard sessions get 0 Enters.
	enterAt := msg1Time.Add(5*time.Minute + 5*time.Second)
	if err := HealSweep(ctx, enterAt); err != nil {
		t.Fatal(err)
	}
	if got := stewCtl.EnterCount(); got != 1 {
		t.Fatalf("steward Enter count = %d, want 1", got)
	}
	for name, ctl := range map[string]*fakeDialogSocket{
		"wait-question": waitCtl,
		"menu-unknown":  menuCtl,
		"half-typed":    halfCtl,
		"board-only":    boardCtl,
		"busy-worker":   busyCtl,
	} {
		if got := ctl.EnterCount(); got != 0 {
			t.Fatalf("%s must receive 0 Enters, got %d", name, got)
		}
	}

	// Unknown menu and half-typed composer recorded "unknown", while recognized question did not.
	if hs, ok := teamrun.LookupHealSession("menu-unknown", os.Getpid(), ""); !ok || !hs.Unknown {
		t.Fatalf("menu-unknown should be marked unknown, got %+v", hs)
	}
	if hs, ok := teamrun.LookupHealSession("half-typed", os.Getpid(), ""); !ok || !hs.Unknown {
		t.Fatalf("half-typed should be marked unknown, got %+v", hs)
	}
	if hs, ok := teamrun.LookupHealSession("wait-question", os.Getpid(), ""); ok && hs.Unknown {
		t.Fatalf("recognized wait-question must not be marked unknown: %+v", hs)
	}

	// Sweep at msg2Time + 5m30s (second stuck message is now >5m old too, and 2m after Enter passed):
	// still ONLY ONE Enter total for the stall (H3), sender + manager (assistant) notified once,
	// and Needs you shows ONE stuck line with Restart button!
	escalateAt := msg2Time.Add(5*time.Minute + 30*time.Second)
	if err := HealSweep(ctx, escalateAt); err != nil {
		t.Fatal(err)
	}
	if got := stewCtl.EnterCount(); got != 1 {
		t.Fatalf("two stuck messages must get at most 1 Enter per stall, got %d", got)
	}
	for _, recipient := range []string{"mgr-sol", "mgr-two", "asst-ora"} {
		posts, _, _, err := bus.Unseen(recipient, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(posts) != 1 {
			t.Fatalf("expected 1 stuck alert to %s, got %d: %+v", recipient, len(posts), posts)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22751/api/sprint/needs", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "127.0.0.1:22751"
	req.AddCookie(cookie)
	waits := s.visibleWaits(req, escalateAt, nil)
	stuckRows := 0
	for _, w := range waits {
		if w.WaitKind == "stuck" {
			stuckRows++
			if w.RestartName != "esme-stew" {
				t.Fatalf("stuck row RestartName = %q, want esme-stew", w.RestartName)
			}
		}
	}
	if stuckRows != 1 {
		t.Fatalf("expected 1 stuck row in Needs you, got %d (%+v)", stuckRows, waits)
	}

	// Once a real turn starts and finishes on the steward, the stall and Needs you row clear.
	recoveredAt := escalateAt.Add(30 * time.Second)
	if err := os.WriteFile(stewLog, []byte("• Checked sprint 994.\r\n  Worked for 6s\r\n› \r\n? for shortcuts\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(stewLog, recoveredAt, recoveredAt); err != nil {
		t.Fatal(err)
	}
	if err := HealSweep(ctx, recoveredAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	waits = s.visibleWaits(req, recoveredAt.Add(time.Minute), nil)
	for _, w := range waits {
		if w.WaitKind == "stuck" {
			t.Fatalf("stuck Needs you row did not clear after turn started: %+v", w)
		}
	}
}
