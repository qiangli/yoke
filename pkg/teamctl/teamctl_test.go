//go:build !windows

package teamctl

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func private(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))
	t.Setenv("BASHY_ASK_DIR", filepath.Join(home, "ask"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	return home
}

func join(t *testing.T, c room.Card) {
	t.Helper()
	c.PID = os.Getpid()
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
}

func TestWhoMayOrder(t *testing.T) {
	private(t)
	join(t, room.Card{ID: "attended", Mode: "interactive"})
	join(t, room.Card{ID: "launched", Mode: "interactive", LaunchedBy: "manager"})
	join(t, room.Card{ID: "unproven", Mode: "interactive"}) // its launcher was not known
	join(t, room.Card{ID: "manager", Mode: "foreman"})
	join(t, room.Card{ID: "worker", Mode: "oneshot"})
	oldP, oldS, oldY, oldO := proveCaller, holdsSeat, ownerYes, openedByPerson
	t.Cleanup(func() { proveCaller, holdsSeat, ownerYes, openedByPerson = oldP, oldS, oldY, oldO })
	openedByPerson = func(c room.Card) bool { return c.ID == "attended" }
	for _, tc := range []struct {
		name     string
		caller   bus.ProvenCaller
		proveErr error
		seat     string
		yes      error
		asked    bool
		ok       bool
	}{
		{"the person", bus.ProvenCaller{Person: true}, nil, "", nil, false, true},
		{"assistant", bus.ProvenCaller{Session: "worker"}, nil, "assistant", nil, true, true},
		{"steward", bus.ProvenCaller{Session: "manager"}, nil, "steward", nil, true, true},
		{"steward, owner says no", bus.ProvenCaller{Session: "manager"}, nil, "steward", errors.New("no"), true, false},
		{"agent working with the person", bus.ProvenCaller{Session: "attended"}, nil, "", nil, true, true},
		{"vendor window of the person", bus.ProvenCaller{Tool: "claude", Names: []string{"claude"}}, nil, "", nil, true, true},
		{"remote channel", bus.ProvenCaller{Tool: "mcp"}, nil, "", nil, false, false},
		{"session another agent opened", bus.ProvenCaller{Session: "launched"}, nil, "", nil, false, false},
		{"session of an unknown launcher", bus.ProvenCaller{Session: "unproven"}, nil, "", nil, false, false},
		{"manager", bus.ProvenCaller{Session: "manager"}, nil, "", nil, false, false},
		{"worker", bus.ProvenCaller{Session: "worker"}, nil, "", nil, false, false},
		{"unknown", bus.ProvenCaller{}, nil, "", nil, false, false},
		{"no login session", bus.ProvenCaller{}, errors.New("no login session"), "", nil, false, false},
		{"no login session even with seat", bus.ProvenCaller{}, errors.New("no login session"), "assistant", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			proveCaller = func() (bus.ProvenCaller, error) { return tc.caller, tc.proveErr }
			holdsSeat = func(label string) (bool, error) { return label == tc.seat, nil }
			ownerYes = func(context.Context, string, string, func(ask.Request)) (string, error) {
				asked = true
				return "yes-" + tc.name, tc.yes
			}
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			// The person's quoted words never replace the yes.
			o := order{words: "stop them all"}
			err := o.allow(cmd, "stop", "Stop?")
			if (err == nil) != tc.ok || asked != tc.asked {
				t.Fatalf("err %v, asked %v", err, asked)
			}
			if !tc.ok && !tc.asked {
				msg := err.Error()
				for _, want := range []string{"terminal window of your own session", "Team page", "bashy steward ping"} {
					if !strings.Contains(msg, want) {
						t.Errorf("refusal %q missing %q", msg, want)
					}
				}
				if strings.Contains(msg, "BASHY_") {
					t.Errorf("refusal must not name an environment variable: %q", msg)
				}
			}
		})
	}
}

func TestStopStartRestartRefusalNamesBothWays(t *testing.T) {
	private(t)
	oldP, oldS := proveCaller, holdsSeat
	t.Cleanup(func() { proveCaller, holdsSeat = oldP, oldS })
	holdsSeat = func(string) (bool, error) { return false, nil }
	for _, tc := range []struct {
		name     string
		caller   bus.ProvenCaller
		proveErr error
	}{
		{"no login session", bus.ProvenCaller{}, errors.New("the caller's identity cannot be proven")},
		{"worker agent", bus.ProvenCaller{Session: "worker"}, nil},
	} {
		for _, verb := range []string{"stop", "start", "restart"} {
			t.Run(tc.name+"/"+verb, func(t *testing.T) {
				proveCaller = func() (bus.ProvenCaller, error) { return tc.caller, tc.proveErr }
				_, err := runTeam(t, verb)
				if err == nil {
					t.Fatalf("bashy team %s succeeded without authority", verb)
				}
				msg := err.Error()
				for _, want := range []string{"bashy team " + verb, "terminal window of your own session", "Team page", "bashy steward ping"} {
					if !strings.Contains(msg, want) {
						t.Errorf("refusal %q missing %q", msg, want)
					}
				}
				if strings.Contains(msg, "BASHY_") {
					t.Errorf("refusal must not name an environment variable: %q", msg)
				}
			})
		}
	}
	proveCaller = func() (bus.ProvenCaller, error) {
		return bus.ProvenCaller{}, errors.New("the caller's identity cannot be proven")
	}
	for _, verb := range []string{"stop", "start", "restart"} {
		t.Run("named no login session/"+verb, func(t *testing.T) {
			_, err := runTeam(t, verb, "alpha")
			if err == nil {
				t.Fatalf("bashy team %s alpha succeeded without login session", verb)
			}
			msg := err.Error()
			for _, want := range []string{"terminal window of your own session", "Team page"} {
				if !strings.Contains(msg, want) {
					t.Errorf("refusal %q missing %q", msg, want)
				}
			}
			if strings.Contains(msg, "BASHY_") {
				t.Errorf("refusal must not name an environment variable: %q", msg)
			}
		})
	}
}

func TestOnlyTheOwnersSettingTurnsTheQuestionOff(t *testing.T) {
	home := private(t)
	if on, err := approvalNeeded(); !on || err != nil {
		t.Fatalf("default: %v %v", on, err)
	}
	dir := filepath.Join(home, ".bashy", "team")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]bool{`{"idle":"1h"}`: true, `{"order_approval":true}`: true, `{"order_approval":false}`: false, `{bad`: true} {
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if on, err := approvalNeeded(); on != want || (err != nil) != (text == `{bad`) {
			t.Errorf("%s: %v %v", text, on, err)
		}
	}
}

func child(t *testing.T, script string) teamrun.Agent {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	time.Sleep(200 * time.Millisecond)
	start, ok := room.PIDStart(cmd.Process.Pid)
	if !ok {
		t.Skip("this system tells no start time")
	}
	return teamrun.Agent{ID: "x", Name: "x", PID: cmd.Process.Pid, Start: start}
}

func TestKillOnlyTheRecordedProcess(t *testing.T) {
	private(t)
	a := child(t, "trap '' TERM; while :; do sleep 0.1; done")
	other := a
	other.Start = "another time"
	none := teamrun.Agent{ID: "y", Name: "y"}
	for _, wrong := range []teamrun.Agent{other, none} {
		if err := (live{}).Kill(wrong); err == nil {
			t.Error("killed a process that was not proven")
		}
	}
	if !sameProcess(a) {
		t.Fatal("the wrong process was stopped")
	}
	if err := killProcess(a, 300*time.Millisecond); err != nil || sameProcess(a) {
		t.Fatalf("a program that ignores the stop signal survived: %v", err)
	}
}

func TestOneShotIsNeverItsLauncher(t *testing.T) {
	private(t)
	join(t, room.Card{ID: "oneshot-1", Nick: "a", Mode: "oneshot"}) // PID is the launcher, here this test
	join(t, room.Card{ID: "caller", Nick: "c", Mode: "interactive"})
	got, err := sessions(bus.ProvenCaller{Session: "caller", Names: []string{"caller"}}, time.Now())
	if err != nil || len(got) != 1 || got[0].ID != "oneshot-1" || got[0].PID != 0 || got[0].Rank != teamrun.Worker {
		t.Fatalf("%+v %v", got, err)
	}
	if err := (live{}).Kill(got[0]); err == nil {
		t.Fatal("the launcher would have been killed")
	}
}

func TestSessionHostIsNeverTheAgent(t *testing.T) {
	private(t)
	// A page or a meeting holds such a session in its own process.
	join(t, room.Card{ID: "held", Nick: "held", Mode: "session", Events: true})
	got, err := sessions(bus.ProvenCaller{}, time.Now())
	if err != nil || len(got) != 1 || got[0].PID != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	if err := (live{}).Kill(got[0]); err == nil {
		t.Fatal("the service that holds the session would have been killed")
	}
}

func TestNameOfAnotherSession(t *testing.T) {
	private(t)
	join(t, room.Card{ID: "a", Mode: "foreman", CtlSock: "none"})
	if _, err := card(teamrun.Agent{ID: "a", Session: "1 an earlier process"}); err == nil {
		t.Fatal("a new session got what was meant for the old one")
	}
}

func TestLimitsStayWithTheAgent(t *testing.T) {
	private(t)
	join(t, room.Card{ID: "limited", Nick: "limited", Mode: "interactive", CtlSock: "none"})
	join(t, room.Card{ID: "unknown", Nick: "unknown", Mode: "interactive", CtlSock: "none"})
	join(t, room.Card{ID: "free", Nick: "free", Mode: "interactive", CtlSock: "none"})
	for id, gated := range map[string]bool{"limited": true, "free": false} {
		if _, err := teamrun.Track(teamrun.Agent{ID: id, Name: id, Kind: "interactive", PID: os.Getpid(), Gated: gated}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := sessions(bus.ProvenCaller{}, time.Now())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for _, a := range got {
		if a.Gated != (a.ID != "free") {
			t.Errorf("%s: gated %v", a.ID, a.Gated)
		}
	}
	// It stays on the list until somebody opened it.
	if _, err := teamrun.Update(func(s *teamrun.State) error {
		s.State = teamrun.Stopped
		s.Agents = []teamrun.Agent{{ID: "gone", Name: "gone", Kind: "interactive", Gated: true, State: teamrun.Ended}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	for range 2 {
		if err := start(cmd); err != nil {
			t.Fatal(err)
		}
		if back, err := missing(); err != nil || len(back) != 1 || back[0].Name != "gone" {
			t.Fatalf("%+v %v", back, err)
		}
	}
}

func TestDamagedRecordIsRepairedByStart(t *testing.T) {
	home := private(t)
	dir := filepath.Join(home, ".bashy", "team")
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := teamrun.Track(teamrun.Agent{ID: "a", Name: "a", Kind: "foreman", Tool: "codex", PID: 1 << 30, Start: "gone", Began: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"run.json", "sessions/0123456789abcdef.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("{half"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := teamrun.MayStart(); !errors.Is(err, teamrun.ErrDamaged) || !strings.Contains(err.Error(), "bashy team start") {
		t.Fatalf("%v", err)
	}
	oldS, oldT, oldC := self, tell, newCard
	t.Cleanup(func() { self, tell, newCard = oldS, oldT, oldC })
	starts := 0
	self = func(string, ...string) (string, error) { starts++; return "20261231-111136.957585000", nil }
	tell = func(string, string) error { return nil }
	newCard = func(teamrun.Agent, string) (room.Card, error) { return room.Card{ID: "a"}, nil }
	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := start(cmd); err != nil || starts != 1 {
		t.Fatalf("%d %v", starts, err)
	}
	if err := teamrun.MayStart(); err != nil {
		t.Error(err)
	}
	if err := start(cmd); err != nil || starts != 1 {
		t.Errorf("started twice: %d %v", starts, err)
	}
}

func TestConversationInLog(t *testing.T) {
	const id = "01a2cb99-8fe5-7f21-9e1c-9e38d12a11aa"
	for _, text := range []string{"Resume this session with:\nclaude --resume " + id + "\n", "To continue this session, run codex resume " + id} {
		log := filepath.Join(t.TempDir(), "log")
		tool := "claude"
		if strings.Contains(text, "codex") {
			tool = "codex"
		}
		talk := "the other one: " + tool + " resume 00000000-8fe5-7f21-9e1c-9e38d12a11aa\n"
		if err := os.WriteFile(log, []byte(talk+text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := conversationIn(tool, log, int64(len(talk))); got != id {
			t.Errorf("%q: %q", text, got)
		}
		if got := conversationIn(tool, log, int64(len(talk+text))); got != "" {
			t.Errorf("talk about a session was taken for the exit: %q", got)
		}
	}
}

func TestStartGivesBackNoMoreRights(t *testing.T) {
	old, oldTell, oldCard := self, tell, newCard
	t.Cleanup(func() { self, tell, newCard = old, oldTell, oldCard })
	newCard = func(teamrun.Agent, string) (room.Card, error) { return room.Card{ID: "a"}, nil }
	var got, told string
	tell = func(_, text string) error { told = text; return nil }
	self = func(_ string, args ...string) (string, error) {
		got = strings.Join(args, " ")
		return "20261231-111136.957585000", nil
	}
	a := teamrun.Agent{Name: "a", Kind: "foreman", Note: "commit abc", Sandbox: "workspace-write", Roots: []string{"/w"}}
	if how, err := bringBack(a); err != nil || !strings.Contains(how, "note") || strings.Contains(got, "--yolo") ||
		!strings.Contains(got, "--sandbox workspace-write --writable-root /w") || !strings.Contains(told, "commit abc") {
		t.Errorf("%s / %v / %s", how, err, got)
	}
	a.Unsafe = true
	if _, err := bringBack(a); err != nil || !strings.Contains(got, "--yolo") {
		t.Errorf("%v / %s", err, got)
	}
	got, a.Unsafe, a.Gated = "", false, true
	var left leftToOwner
	if how, err := bringBack(a); !errors.As(err, &left) || got != "" || how != "" {
		t.Errorf("an agent with limits came back without them: %s / %v / %s", how, err, got)
	}
}

func TestStewardResumeAtLaunch(t *testing.T) {
	old := self
	t.Cleanup(func() { self = old })
	const thread = "12345678-abcd-4000-9000-123456789abc"
	refused := errors.New("fixture refused launch")
	self = func(_ string, args ...string) (string, error) {
		if !strings.Contains(strings.Join(args, " "), "--resume-conversation "+thread) {
			t.Errorf("steward first turn starts without saved conversation: %q", args)
		}
		return "", refused
	}
	if how, err := bringBack(teamrun.Agent{Kind: "steward", Name: "fixture", Tool: "codex", Conversation: thread}); how != "" || !errors.Is(err, refused) {
		t.Fatal(how, err)
	}
}

func TestStoppedMailbox(t *testing.T) {
	private(t)
	store := fleet.NewInstanceStore(t.TempDir())
	old := bus.InstanceStoreFn
	bus.InstanceStoreFn = func() *fleet.InstanceStore { return store }
	t.Cleanup(func() { bus.InstanceStoreFn = old })
	inst, err := store.Open(fleet.Family{Name: "agent", Display: "Agent", Policy: "single", Bindings: []string{"codex:fixture"}}, fleet.OpenOptions{Label: "window"})
	if err != nil {
		t.Fatal(err)
	}
	join(t, room.Card{ID: "window", Mode: "interactive", Principal: inst.URN(), SessionClaim: "fixture", CtlSock: "ctl"})
	agents, err := sessions(bus.ProvenCaller{}, time.Now())
	if err != nil || len(agents) != 1 || agents[0].MailInstance != inst.UUID {
		t.Fatal(agents, err)
	}
	st := teamrun.State{Agents: agents}
	st.Agents[0].State = teamrun.Killed
	if retireStoppedMailboxes(st) == nil {
		t.Fatal("retired a live window")
	}
	room.Leave("window")
	if err := retireStoppedMailboxes(st); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(inst.UUID); err != nil || got.Active() {
		t.Fatal("window not retired", err)
	}
}

func TestMailboxFailureStillRestarts(t *testing.T) {
	private(t)
	var warnings strings.Builder
	cmd := &cobra.Command{}
	cmd.SetErr(&warnings)
	st := teamrun.State{Agents: []teamrun.Agent{{Kind: "interactive", MailInstance: "missing", State: teamrun.Killed}}}
	started := false
	err := finishRestart(cmd, st, func(*cobra.Command) error { started = true; return nil })
	if !started || err == nil || !strings.Contains(err.Error(), "mailbox") || warnings.Len() == 0 {
		t.Fatal(started, err, warnings.String())
	}
}

func TestStewardFromNote(t *testing.T) {
	private(t)
	old, oldCard := self, newCard
	t.Cleanup(func() { self = old; newCard = oldCard })
	newCard = func(teamrun.Agent, string) (room.Card, error) { return room.Card{ID: "fixture"}, nil }
	var args string
	self = func(_ string, a ...string) (string, error) { args = strings.Join(a, " "); return "", nil }
	a := teamrun.Agent{Kind: "steward", Name: "fixture", Tool: "other", Conversation: "missing"}
	how, err := bringBack(a)
	if err != nil || !strings.Contains(how, "started new, from its note: other cannot load") || strings.Contains(args, "resume") {
		t.Fatal(how, err, args)
	}
	self = func(_ string, a ...string) (string, error) { return "", errors.New("gone") }
	a.Tool = "codex"
	if _, err := bringBack(a); err == nil || !strings.Contains(err.Error(), "bashy team start --steward-from-note") {
		t.Fatal(err)
	}
	if startCmd().Flags().Lookup("steward-from-note") == nil {
		t.Fatal("missing recovery flag")
	}
}
