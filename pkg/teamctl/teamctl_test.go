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
	join(t, room.Card{ID: "manager", Mode: "foreman"})
	join(t, room.Card{ID: "worker", Mode: "oneshot"})
	oldP, oldS, oldY := proveCaller, holdsSeat, ownerYes
	t.Cleanup(func() { proveCaller, holdsSeat, ownerYes = oldP, oldS, oldY })
	for _, tc := range []struct {
		name   string
		caller bus.ProvenCaller
		seat   string
		yes    error
		asked  bool
		ok     bool
	}{
		{"the person", bus.ProvenCaller{Person: true}, "", nil, false, true},
		{"assistant", bus.ProvenCaller{Session: "worker"}, "assistant", nil, true, true},
		{"steward", bus.ProvenCaller{Session: "manager"}, "steward", nil, true, true},
		{"steward, owner says no", bus.ProvenCaller{Session: "manager"}, "steward", errors.New("no"), true, false},
		{"agent working with the person", bus.ProvenCaller{Session: "attended"}, "", nil, true, true},
		{"vendor window of the person", bus.ProvenCaller{Tool: "claude", Names: []string{"claude"}}, "", nil, true, true},
		{"remote channel", bus.ProvenCaller{Tool: "mcp"}, "", nil, false, false},
		{"session another agent opened", bus.ProvenCaller{Session: "launched"}, "", nil, false, false},
		{"manager", bus.ProvenCaller{Session: "manager"}, "", nil, false, false},
		{"worker", bus.ProvenCaller{Session: "worker"}, "", nil, false, false},
		{"unknown", bus.ProvenCaller{}, "", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := false
			proveCaller = func() (bus.ProvenCaller, error) { return tc.caller, nil }
			holdsSeat = func(label string) (bool, error) { return label == tc.seat, nil }
			ownerYes = func(context.Context, string, string, string, func(ask.Request)) (string, error) {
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
			if tc.ok && tc.asked {
				if err := o.allow(cmd, "stop", "Stop?"); err == nil {
					t.Error("one yes was used twice")
				}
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

func TestConversationInLog(t *testing.T) {
	const id = "01a2cb99-8fe5-7f21-9e1c-9e38d12a11aa"
	for _, text := range []string{"Resume this session with:\nclaude --resume " + id + "\n", "To continue this session, run codex resume " + id} {
		log := filepath.Join(t.TempDir(), "log")
		if err := os.WriteFile(log, []byte(strings.Repeat("x\n", 50)+text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := conversationIn(log); got != id {
			t.Errorf("%q: %q", text, got)
		}
	}
}

func TestStartGivesBackNoMoreRights(t *testing.T) {
	old, oldTell := self, tell
	t.Cleanup(func() { self, tell = old, oldTell })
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
}
