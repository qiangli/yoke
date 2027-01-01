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
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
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

	// Assistant session directly above the steward in the chain of command.
	_, _ = makeSession("asst-ora", "claude", "interactive", "",
		"⏺ Ready.\r\n✻ Cooked for 3s\r\n❯ \r\n? for shortcuts\r\n")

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
	// still ONLY ONE Enter total for the stall, ONLY the one directly above the steward
	// (assistant asst-ora) is notified once with what was seen and the resume command,
	// senders get nothing, and Needs you gets NO line while an agent in the chain remains.
	escalateAt := msg2Time.Add(5*time.Minute + 30*time.Second)
	if err := HealSweep(ctx, escalateAt); err != nil {
		t.Fatal(err)
	}
	if got := stewCtl.EnterCount(); got != 1 {
		t.Fatalf("two stuck messages must get at most 1 Enter per stall, got %d", got)
	}
	asstPosts, _, _, err := bus.Unseen("asst-ora", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(asstPosts) != 1 {
		t.Fatalf("expected 1 stuck alert to direct superior asst-ora, got %d: %+v", len(asstPosts), asstPosts)
	}
	if !strings.Contains(asstPosts[0].Body, "bashy chat steer esme-stew") || !strings.Contains(asstPosts[0].Body, "bashy team restart esme-stew") {
		t.Fatalf("alert to asst-ora missing resume/restart commands: %q", asstPosts[0].Body)
	}
	for _, sender := range []string{"mgr-sol", "mgr-two"} {
		posts, _, _, err := bus.Unseen(sender, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(posts) != 0 {
			t.Fatalf("sender %s must not be notified directly, got %+v", sender, posts)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22751/api/sprint/needs", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Host = "127.0.0.1:22751"
	req.AddCookie(cookie)
	for _, w := range s.visibleWaits(req, escalateAt, nil) {
		if w.WaitKind == "stuck" {
			t.Fatalf("Needs you must not show stuck row while assistant is still left in chain: %+v", w)
		}
	}

	// After 2 more minutes with asst-ora also silent, nobody in the chain is left ->
	// Needs you shows ONE stuck line with the Restart button.
	ownerAt := escalateAt.Add(2*time.Minute + 5*time.Second)
	if err := HealSweep(ctx, ownerAt); err != nil {
		t.Fatal(err)
	}
	waits := s.visibleWaits(req, ownerAt, nil)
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
		t.Fatalf("expected 1 stuck row in Needs you once chain is exhausted, got %d (%+v)", stuckRows, waits)
	}

	// Once a real turn starts and finishes on the steward, the stall and Needs you row clear.
	recoveredAt := ownerAt.Add(30 * time.Second)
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

type chainSessSpec struct {
	id, mode, role string
	sprint         int64
}

func TestHealChainEscalation(t *testing.T) {
	runChainFixture := func(t *testing.T, reviewer string, extra ...chainSessSpec) (
		h http.Handler,
		s *server,
		cookie *http.Cookie,
		req *http.Request,
		base time.Time,
		logs map[string]string,
		ctls map[string]*fakeDialogSocket,
	) {
		t.Helper()
		handler, srv, ck, pool := setupTeamTestEnv(t)
		root := t.TempDir()
		bhome := os.Getenv("BASHY_HOME")
		t.Setenv("BASHY_MB_DIR", filepath.Join(bhome, "mb"))
		t.Setenv("BASHY_ROOM_DIR", filepath.Join(bhome, "room"))
		t.Setenv("BASHY_ASK_DIR", filepath.Join(bhome, "ask"))
		t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "run"))
		if err := os.MkdirAll(filepath.Join(root, "run"), 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()

		specs := []chainSessSpec{
			{id: "wrk-ada", mode: "session", sprint: 994},
			{id: "mgr-bea", mode: "foreman", role: "conductor", sprint: 994},
			{id: "stew-esme", mode: "steward", sprint: 0},
			{id: "asst-ora", mode: "interactive", sprint: 0},
		}
		specs = append(specs, extra...)

		cat := fleet.New()
		for _, sp := range specs {
			a := fleet.Agent{Name: sp.id, Nick: sp.id, Tool: "codex", Model: "secret-model-1"}
			if err := cat.SaveAgent(a); err != nil {
				t.Fatal(err)
			}
			saved, _ := cat.Agent(a.Name)
			pool.Agents = append(pool.Agents, dispatch.Agent{Name: a.Name, MemberID: saved.ID, Nick: a.Nick, Tool: a.Tool, Model: a.Model, Band: 4})
			if _, err := pool.Bind(ctx, a.Name); err != nil {
				t.Fatal(err)
			}
		}

		roleSprintSeatsSwap(t, 994, "mgr-bea", reviewer)

		oldSteward, oldAssistant := currentSteward, currentAssistant
		currentSteward = func() string { return "stew-esme" }
		currentAssistant = func() (string, string) { return "asst-ora", "Ora" }
		t.Cleanup(func() {
			currentSteward = oldSteward
			currentAssistant = oldAssistant
		})

		sockDir, err := os.MkdirTemp("", "hlc-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Remove(sockDir) })

		base = time.Date(2027, 1, 1, 14, 0, 0, 0, time.UTC)
		logs = map[string]string{}
		ctls = map[string]*fakeDialogSocket{}
		idleScreen := "Worked for 12s\r\n› \r\n? for shortcuts\r\n"
		for i, sess := range specs {
			ctl := startFakeDialogSocket(t, sockDir, i+1, idleScreen)
			logPath := filepath.Join(root, sess.id+".log")
			if err := os.WriteFile(logPath, []byte(idleScreen), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(logPath, base, base); err != nil {
				t.Fatal(err)
			}
			if err := room.Join(room.Card{
				ID:      sess.id,
				Member:  sess.id,
				Nick:    sess.id,
				Tool:    "codex",
				Mode:    sess.mode,
				Role:    sess.role,
				Sprint:  sess.sprint,
				PID:     os.Getpid(),
				CtlSock: ctl.sockPath,
				LogPath: logPath,
				Joined:  base.Format(time.RFC3339),
			}); err != nil {
				t.Fatal(err)
			}
			id := sess.id
			t.Cleanup(func() { room.Leave(id) })
			logs[sess.id] = logPath
			ctls[sess.id] = ctl
		}

		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22751/api/sprint/needs", nil)
		r.RemoteAddr = "127.0.0.1:5555"
		r.Host = "127.0.0.1:22751"
		r.AddCookie(ck)
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 22751}))
		return handler, srv, ck, r, base, logs, ctls
	}

	setStuckScreen := func(t *testing.T, logs map[string]string, ctls map[string]*fakeDialogSocket, id, sender, body string, msgAt time.Time) {
		t.Helper()
		steerLine := (bus.MessageSender{Name: sender}).SteerLine(body)
		screen := "Worked for 12s\r\n› " + steerLine + "\r\n? for shortcuts\r\n"
		if err := os.WriteFile(logs[id], []byte(screen), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(logs[id], msgAt, msgAt)
		ctls[id].SetScreen(screen)
		if err := room.Emit(room.Event{Type: room.EventSteer, TS: msgAt.Format(time.RFC3339), Actor: sender, Target: id, Body: body}); err != nil {
			t.Fatal(err)
		}
	}

	countStuckNeeds := func(s *server, req *http.Request, now time.Time) []needView {
		var out []needView
		for _, w := range s.visibleWaits(req, now, nil) {
			if w.WaitKind == "stuck" {
				out = append(out, w)
			}
		}
		return out
	}

	t.Run("full_chain_to_owner_once", func(t *testing.T) {
		_, s, _, req, base, logs, ctls := runChainFixture(t, "", chainSessSpec{id: "sup-cal", mode: "session", role: "supervisor", sprint: 994})
		ctx := context.Background()

		msgAt := base.Add(1 * time.Minute)
		setStuckScreen(t, logs, ctls, "wrk-ada", "peer-dev", "finish story", msgAt)

		// 1. At msgAt + 5m05s: 1 automatic Enter sent to worker; nobody told yet.
		enterAt := msgAt.Add(5*time.Minute + 5*time.Second)
		if err := HealSweep(ctx, enterAt); err != nil {
			t.Fatal(err)
		}
		if got := ctls["wrk-ada"].EnterCount(); got != 1 {
			t.Fatalf("worker Enter count = %d, want 1", got)
		}

		// 2. Worker silent +2m -> ONLY manager (mgr-bea) is told once.
		step1 := enterAt.Add(2 * time.Minute)
		if err := HealSweep(ctx, step1); err != nil {
			t.Fatal(err)
		}
		if err := HealSweep(ctx, step1.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		mgrPosts, _, _, _ := bus.Unseen("mgr-bea", 10)
		if len(mgrPosts) != 1 {
			t.Fatalf("want 1 message to mgr-bea, got %d: %+v", len(mgrPosts), mgrPosts)
		}
		if !strings.Contains(mgrPosts[0].Body, "wrk-ada") || !strings.Contains(mgrPosts[0].Body, "bashy chat steer wrk-ada") {
			t.Fatalf("mgr-bea notice missing details/command: %q", mgrPosts[0].Body)
		}
		for _, other := range []string{"peer-dev", "sup-cal", "stew-esme", "asst-ora"} {
			if p, _, _, _ := bus.Unseen(other, 10); len(p) != 0 {
				t.Fatalf("%s must have 0 messages at step 1, got %+v", other, p)
			}
		}
		if stuck := countStuckNeeds(s, req, step1); len(stuck) != 0 {
			t.Fatalf("owner must have 0 Needs you lines at step 1, got %+v", stuck)
		}

		// 3. Manager also silent +2m -> ONLY sprint 994 supervisor (sup-cal) is told once.
		step2 := step1.Add(2 * time.Minute)
		if err := HealSweep(ctx, step2); err != nil {
			t.Fatal(err)
		}
		supPosts, _, _, _ := bus.Unseen("sup-cal", 10)
		if len(supPosts) != 1 || !strings.Contains(supPosts[0].Body, "mgr-bea") {
			t.Fatalf("want 1 message to sup-cal naming silent mgr-bea, got %+v", supPosts)
		}
		for _, other := range []string{"stew-esme", "asst-ora"} {
			if p, _, _, _ := bus.Unseen(other, 10); len(p) != 0 {
				t.Fatalf("%s must have 0 messages at step 2, got %+v", other, p)
			}
		}
		if stuck := countStuckNeeds(s, req, step2); len(stuck) != 0 {
			t.Fatalf("owner must have 0 Needs you lines at step 2, got %+v", stuck)
		}

		// 4. Supervisor also silent +2m -> ONLY steward (stew-esme) is told once.
		step3 := step2.Add(2 * time.Minute)
		if err := HealSweep(ctx, step3); err != nil {
			t.Fatal(err)
		}
		stewPosts, _, _, _ := bus.Unseen("stew-esme", 10)
		if len(stewPosts) != 1 || !strings.Contains(stewPosts[0].Body, "sup-cal") {
			t.Fatalf("want 1 message to stew-esme naming silent sup-cal, got %+v", stewPosts)
		}
		if p, _, _, _ := bus.Unseen("asst-ora", 10); len(p) != 0 {
			t.Fatalf("asst-ora must have 0 messages at step 3, got %+v", p)
		}
		if stuck := countStuckNeeds(s, req, step3); len(stuck) != 0 {
			t.Fatalf("owner must have 0 Needs you lines at step 3, got %+v", stuck)
		}

		// 5. Steward also silent +2m -> ONLY personal assistant (asst-ora) is told once.
		step4 := step3.Add(2 * time.Minute)
		if err := HealSweep(ctx, step4); err != nil {
			t.Fatal(err)
		}
		asstPosts, _, _, _ := bus.Unseen("asst-ora", 10)
		if len(asstPosts) != 1 || !strings.Contains(asstPosts[0].Body, "stew-esme") {
			t.Fatalf("want 1 message to asst-ora naming silent stew-esme, got %+v", asstPosts)
		}
		if stuck := countStuckNeeds(s, req, step4); len(stuck) != 0 {
			t.Fatalf("owner must have 0 Needs you lines at step 4, got %+v", stuck)
		}

		// 6. Assistant also silent +2m (whole chain silent, nobody left) ->
		// owner gets EXACTLY ONE line in Needs you (with Restart button); no repeats.
		step5 := step4.Add(2 * time.Minute)
		if err := HealSweep(ctx, step5); err != nil {
			t.Fatal(err)
		}
		if err := HealSweep(ctx, step5.Add(2*time.Minute)); err != nil {
			t.Fatal(err)
		}
		stuck := countStuckNeeds(s, req, step5.Add(2*time.Minute))
		if len(stuck) != 1 || stuck[0].RestartName != "wrk-ada" {
			t.Fatalf("want exactly 1 stuck Needs you line for owner with RestartName=wrk-ada, got %+v", stuck)
		}
		for _, who := range []string{"mgr-bea", "sup-cal", "stew-esme", "asst-ora"} {
			if p, _, _, _ := bus.Unseen(who, 10); len(p) != 1 {
				t.Fatalf("want exactly 1 total message to %s without repeats, got %d", who, len(p))
			}
		}
	})

	t.Run("agent_speaks_again_nothing_more_sent", func(t *testing.T) {
		_, s, _, req, base, logs, ctls := runChainFixture(t, "", chainSessSpec{id: "sup-cal", mode: "session", role: "supervisor", sprint: 994})
		ctx := context.Background()

		msgAt := base.Add(1 * time.Minute)
		setStuckScreen(t, logs, ctls, "wrk-ada", "peer-dev", "run unit tests", msgAt)

		enterAt := msgAt.Add(5*time.Minute + 5*time.Second)
		if err := HealSweep(ctx, enterAt); err != nil {
			t.Fatal(err)
		}
		step1 := enterAt.Add(2 * time.Minute)
		if err := HealSweep(ctx, step1); err != nil {
			t.Fatal(err)
		}
		if p, _, _, _ := bus.Unseen("mgr-bea", 10); len(p) != 1 {
			t.Fatalf("want mgr-bea told once, got %d", len(p))
		}
		if p, _, _, _ := bus.Unseen("peer-dev", 10); len(p) != 0 {
			t.Fatalf("sender must receive 0 messages, got %+v", p)
		}
		if stuck := countStuckNeeds(s, req, step1); len(stuck) != 0 {
			t.Fatalf("owner must receive 0 Needs you lines at step 1, got %+v", stuck)
		}

		spokeAt := step1.Add(45 * time.Second)
		if err := os.WriteFile(logs["wrk-ada"], []byte("• Unit tests passed.\r\n  Worked for 8s\r\n› \r\n? for shortcuts\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(logs["wrk-ada"], spokeAt, spokeAt)

		for _, d := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 12 * time.Minute} {
			if err := HealSweep(ctx, step1.Add(d)); err != nil {
				t.Fatal(err)
			}
		}
		for _, upper := range []string{"sup-cal", "stew-esme", "asst-ora"} {
			if p, _, _, _ := bus.Unseen(upper, 10); len(p) != 0 {
				t.Fatalf("after worker spoke again, %s must receive 0 messages, got %+v", upper, p)
			}
		}
		if stuck := countStuckNeeds(s, req, step1.Add(12*time.Minute)); len(stuck) != 0 {
			t.Fatalf("after worker spoke again, owner must receive 0 Needs you lines, got %+v", stuck)
		}
	})

	t.Run("all_sessions_in_chain_stuck_still_one_owner_line", func(t *testing.T) {
		_, s, _, req, base, logs, ctls := runChainFixture(t, "", chainSessSpec{id: "sup-cal", mode: "session", role: "supervisor", sprint: 994})
		ctx := context.Background()

		msgAt := base.Add(1 * time.Minute)
		for _, id := range []string{"wrk-ada", "mgr-bea", "sup-cal", "stew-esme", "asst-ora"} {
			setStuckScreen(t, logs, ctls, id, "peer-dev", "ping "+id, msgAt)
		}

		cur := msgAt.Add(5*time.Minute + 5*time.Second)
		for range 6 {
			if err := HealSweep(ctx, cur); err != nil {
				t.Fatal(err)
			}
			cur = cur.Add(2 * time.Minute)
		}
		stuck := countStuckNeeds(s, req, cur)
		if len(stuck) != 1 {
			t.Fatalf("whole chain stuck must surface at most 1 stuck line for owner, got %d: %+v", len(stuck), stuck)
		}
	})

	t.Run("notified_superior_speaks_stops_further_climb", func(t *testing.T) {
		_, s, _, req, base, logs, ctls := runChainFixture(t, "", chainSessSpec{id: "sup-cal", mode: "session", role: "supervisor", sprint: 994})
		ctx := context.Background()

		msgAt := base.Add(1 * time.Minute)
		setStuckScreen(t, logs, ctls, "wrk-ada", "peer-dev", "check build", msgAt)

		enterAt := msgAt.Add(5*time.Minute + 5*time.Second)
		if err := HealSweep(ctx, enterAt); err != nil {
			t.Fatal(err)
		}
		step1 := enterAt.Add(2 * time.Minute)
		if err := HealSweep(ctx, step1); err != nil {
			t.Fatal(err)
		}
		if p, _, _, _ := bus.Unseen("mgr-bea", 10); len(p) != 1 {
			t.Fatalf("want mgr-bea told once, got %d", len(p))
		}
		if p, _, _, _ := bus.Unseen("peer-dev", 10); len(p) != 0 {
			t.Fatalf("sender must receive 0 messages, got %+v", p)
		}
		if stuck := countStuckNeeds(s, req, step1); len(stuck) != 0 {
			t.Fatalf("owner must receive 0 Needs you lines at step 1, got %+v", stuck)
		}

		mgrSpokeAt := step1.Add(30 * time.Second)
		if err := os.WriteFile(logs["mgr-bea"], []byte("• Holding restart while build finishes.\r\n  Worked for 4s\r\n› \r\n? for shortcuts\r\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(logs["mgr-bea"], mgrSpokeAt, mgrSpokeAt)

		for _, d := range []time.Duration{2 * time.Minute, 4 * time.Minute, 8 * time.Minute} {
			if err := HealSweep(ctx, step1.Add(d)); err != nil {
				t.Fatal(err)
			}
		}
		for _, upper := range []string{"sup-cal", "stew-esme", "asst-ora"} {
			if p, _, _, _ := bus.Unseen(upper, 10); len(p) != 0 {
				t.Fatalf("after manager answered, %s must receive 0 messages, got %+v", upper, p)
			}
		}
		if stuck := countStuckNeeds(s, req, step1.Add(8*time.Minute)); len(stuck) != 0 {
			t.Fatalf("after manager answered, owner must receive 0 Needs you lines, got %+v", stuck)
		}
	})

	t.Run("supervisor_of_another_sprint_is_not_told", func(t *testing.T) {
		_, s, _, req, base, logs, ctls := runChainFixture(t, "", chainSessSpec{id: "sup-other", mode: "session", role: "supervisor", sprint: 995})
		ctx := context.Background()

		msgAt := base.Add(1 * time.Minute)
		setStuckScreen(t, logs, ctls, "wrk-ada", "peer-dev", "finish story", msgAt)

		enterAt := msgAt.Add(5*time.Minute + 5*time.Second)
		if err := HealSweep(ctx, enterAt); err != nil {
			t.Fatal(err)
		}
		// Step 1: mgr-bea told.
		step1 := enterAt.Add(2 * time.Minute)
		if err := HealSweep(ctx, step1); err != nil {
			t.Fatal(err)
		}
		if p, _, _, _ := bus.Unseen("mgr-bea", 10); len(p) != 1 {
			t.Fatalf("want mgr-bea told once at step 1, got %d", len(p))
		}
		// Step 2: mgr-bea stays silent -> skips sprint 995's supervisor and tells steward directly.
		step2 := step1.Add(2 * time.Minute)
		if err := HealSweep(ctx, step2); err != nil {
			t.Fatal(err)
		}
		if p, _, _, _ := bus.Unseen("sup-other", 10); len(p) != 0 {
			t.Fatalf("supervisor of another sprint (995) must NEVER be told for sprint 994, got %+v", p)
		}
		if p, _, _, _ := bus.Unseen("stew-esme", 10); len(p) != 1 {
			t.Fatalf("want stew-esme told once at step 2 when sprint 994 has no supervisor, got %d", len(p))
		}
		// Climb through assistant to owner; sup-other still gets 0 messages.
		step3 := step2.Add(2 * time.Minute)
		_ = HealSweep(ctx, step3)
		step4 := step3.Add(2 * time.Minute)
		_ = HealSweep(ctx, step4)
		if p, _, _, _ := bus.Unseen("sup-other", 10); len(p) != 0 {
			t.Fatalf("sup-other received messages during climb: %+v", p)
		}
		if stuck := countStuckNeeds(s, req, step4); len(stuck) != 1 {
			t.Fatalf("want 1 Needs you line at end of chain, got %+v", stuck)
		}
	})

	t.Run("reviewer_is_never_told_and_team_surfaces_keep_old_answers", func(t *testing.T) {
		h, s, cookie, req, base, logs, ctls := runChainFixture(t, "rev-gita",
			chainSessSpec{id: "rev-gita", mode: "session", role: "reviewer", sprint: 994},
			chainSessSpec{id: "sup-other", mode: "session", role: "supervisor", sprint: 995},
		)
		ctx := context.Background()

		// Verify Team reports_to, BossOf, and wait visibility give the old answers unchanged:
		// mgr-bea reports_to steward (never rev-gita and never sup-other).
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
		byName := map[string]teamMemberView{}
		for _, mv := range payload.Members {
			byName[mv.Name] = mv
		}
		if got := byName["mgr-bea"].ReportsTo; got != "steward" {
			t.Fatalf("mgr-bea Team reports_to = %q, want \"steward\"", got)
		}
		if got := byName["wrk-ada"].ReportsTo; got != "conductor:994" {
			t.Fatalf("wrk-ada Team reports_to = %q, want \"conductor:994\"", got)
		}

		bossCtx, _, err := team.PeekBossContext(base)
		if err != nil {
			t.Fatal(err)
		}
		bossCtx.Steward, bossCtx.StewardRunning = "stew-esme", true
		if b := team.BossOf(team.Member{Name: "mgr-bea", Sprint: 994, Seats: []string{"conductor:994"}}, bossCtx); b.Role != "steward" {
			t.Fatalf("BossOf(mgr-bea) = %+v, want steward", b)
		}
		if b := team.BossOf(team.Member{Name: "sup-994", Sprint: 994, Role: "supervisor", State: "leased"}, bossCtx); b.Role != "conductor:994" {
			t.Fatalf("BossOf(Role:supervisor in sprint) = %+v, want old answer conductor:994", b)
		}
		bossCtxWithDeputy := bossCtx
		bossCtxWithDeputy.Members["mgr-bea"] = team.Member{Name: "mgr-bea", State: "live", Session: "mgr-bea", Sprint: 994, Seats: []string{"conductor:994"}}
		if b := team.BossOf(team.Member{Name: "dep-x", State: "live", Session: "dep-x", Starter: "mgr-bea", Seats: []string{"deputy:x"}}, bossCtxWithDeputy); b.Kind != "starter" || b.Member != "mgr-bea" {
			t.Fatalf("BossOf(deputy:x started by mgr-bea) = %+v, want old answer starter mgr-bea", b)
		}
		t.Setenv("BASHY_AGENT", "mgr-bea")
		route, _, rerr := team.RouteRequest("conductor:994", team.RequestScope{Kind: "info", Sprint: "994"}, base)
		t.Setenv("BASHY_AGENT", "")
		if rerr != nil {
			t.Fatalf("RouteRequest(conductor:994): %v", rerr)
		}
		for _, link := range route.Chain {
			if link == "rev-gita" || link == "sup-other" || link == "supervisor" {
				t.Fatalf("conductor:994 route chain %v unexpectedly contains %q", route.Chain, link)
			}
		}

		// Wait visibility: if steward & assistant are absent while rev-gita and sup-other are live,
		// a quiet wait on mgr-bea is NOT hidden as agent-watched (neither rev-gita nor sup-other sets boss.Watched).
		freshNow := time.Now().UTC()
		for _, freshID := range []string{"wrk-ada", "rev-gita", "sup-other", "stew-esme", "asst-ora"} {
			_ = os.Chtimes(logs[freshID], freshNow, freshNow)
		}
		if err := os.WriteFile(logs["mgr-bea"], []byte("running build...\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(logs["mgr-bea"], freshNow.Add(-16*time.Minute), freshNow.Add(-16*time.Minute))
		waitsWithSteward := s.visibleWaits(req, freshNow, nil)
		for _, w := range waitsWithSteward {
			if w.WaitKind == "unwatched" {
				t.Fatalf("mgr-bea quiet wait should be watched by live steward, got %+v", waitsWithSteward)
			}
		}
		currentSteward = func() string { return "" }
		currentAssistant = func() (string, string) { return "", "" }
		room.Leave("stew-esme")
		room.Leave("asst-ora")
		waitsNoUpper := s.visibleWaits(req, freshNow, nil)
		sawUnwatched := false
		for _, w := range waitsNoUpper {
			if w.WaitKind == "unwatched" {
				sawUnwatched = true
			}
		}
		if !sawUnwatched {
			t.Fatalf("mgr-bea wait was hidden by reviewer/other-sprint supervisor: waits=%+v", waitsNoUpper)
		}
		// Restore steward & assistant and timestamps for heal escalation check.
		currentSteward = func() string { return "stew-esme" }
		currentAssistant = func() (string, string) { return "asst-ora", "Ora" }
		idleScreen := "Worked for 12s\r\n› \r\n? for shortcuts\r\n"
		_ = os.WriteFile(logs["mgr-bea"], []byte(idleScreen), 0o600)
		for _, id := range []string{"wrk-ada", "mgr-bea", "rev-gita", "sup-other", "stew-esme", "asst-ora"} {
			_ = os.Chtimes(logs[id], base, base)
		}
		for _, restore := range []chainSessSpec{
			{id: "stew-esme", mode: "steward", sprint: 0},
			{id: "asst-ora", mode: "interactive", sprint: 0},
		} {
			if err := room.Join(room.Card{
				ID: restore.id, Member: restore.id, Nick: restore.id, Tool: "codex",
				Mode: restore.mode, PID: os.Getpid(), CtlSock: ctls[restore.id].sockPath,
				LogPath: logs[restore.id], Joined: base.Format(time.RFC3339),
			}); err != nil {
				t.Fatal(err)
			}
		}

		// Now run heal escalation when wrk-ada and mgr-bea are silent: rev-gita must NEVER be told.
		msgAt := base.Add(1 * time.Minute)
		setStuckScreen(t, logs, ctls, "wrk-ada", "peer-dev", "review check", msgAt)

		enterAt := msgAt.Add(5*time.Minute + 5*time.Second)
		if err := HealSweep(ctx, enterAt); err != nil {
			t.Fatal(err)
		}
		step1 := enterAt.Add(2 * time.Minute)
		if err := HealSweep(ctx, step1); err != nil {
			t.Fatal(err)
		}
		step2 := step1.Add(2 * time.Minute)
		if err := HealSweep(ctx, step2); err != nil {
			t.Fatal(err)
		}
		if p, _, _, _ := bus.Unseen("rev-gita", 10); len(p) != 0 {
			t.Fatalf("reviewer rev-gita must NEVER be told as a superior, got %+v", p)
		}
		if p, _, _, _ := bus.Unseen("stew-esme", 10); len(p) != 1 {
			t.Fatalf("want stew-esme told once at step 2, got %d", len(p))
		}
		step3 := step2.Add(2 * time.Minute)
		_ = HealSweep(ctx, step3)
		step4 := step3.Add(2 * time.Minute)
		_ = HealSweep(ctx, step4)
		if p, _, _, _ := bus.Unseen("rev-gita", 10); len(p) != 0 {
			t.Fatalf("reviewer rev-gita received messages during climb: %+v", p)
		}
		if stuck := countStuckNeeds(s, req, step4); len(stuck) != 1 {
			t.Fatalf("want 1 Needs you line at end of chain, got %+v", stuck)
		}
	})
}

func roleSprintSeatsSwap(t *testing.T, sprint int64, manager, reviewer string) {
	t.Helper()
	old := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{
			Number:   sprint,
			Open:     true,
			Title:    "Sprint heal test",
			Holder:   manager,
			Reviewer: reviewer,
			Liveness: role.LivenessLive,
		}}, nil
	}
	t.Cleanup(func() { role.SprintSeats = old })
}
