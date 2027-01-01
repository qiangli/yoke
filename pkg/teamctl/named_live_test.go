//go:build !windows

package teamctl

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/foreman"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestNamedProcess(t *testing.T) {
	switch os.Getenv("YOKE_NAMED_HELPER") {
	case "chat":
		fmt.Println("❯ fixture ready")
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			line := scanner.Text()

			fmt.Println("❯ accepted")
			if _, after, ok := strings.Cut(line, "team pause --ack "); ok {
				cards, e := room.PeekMembers()
				if e != nil || len(cards) != 1 {
					t.Fatal("expected one session")
				}
				if e := teamrun.Acknowledge(cards[0].ID, cards[0].HolderStart, strings.Fields(after)[0]); e != nil {
					t.Fatal(e)
				}
			}
			if strings.Contains(line, "team ready") {
				cards, e := room.PeekMembers()
				if e != nil || len(cards) != 1 {
					t.Fatal("expected one agent")
				}
				if _, e := teamrun.Answer([]string{cards[0].ID}, "trial note", "", 0, time.Now()); e != nil {
					t.Fatal(e)
				}
			}
			if strings.Contains(line, "/quit") || strings.Contains(line, "/exit") {
				return
			}
		}
	case "foreman":
		s, e := foreman.Start(t.Context(), foreman.Options{ID: "fixture", Goal: "wait", MaxRuntime: time.Minute})
		if e != nil {
			t.Fatal(e)
		}
		ready := make(chan string, 1)
		done := make(chan error, 1)
		go func() { done <- s.ServeControl(t.Context(), ready) }()
		select {
		case <-ready:
		case err := <-done:
			t.Fatal(err)
		}
		c := room.Card{ID: "trial", Nick: "trial", Mode: "foreman", PID: os.Getpid(), CtlSock: "fixture", LogPath: os.Getenv("YOKE_TRIAL_LOG")}
		if e := room.Join(c); e != nil {
			t.Fatal(e)
		}
		defer room.Leave(c.ID)
		if e := <-done; e != nil {
			t.Fatal(e)
		}
	}
}

func TestNamedLiveForeman(t *testing.T) {
	namedFixture(t)
	t.Setenv("BASHY_FOREMAN_DIR", t.TempDir())
	path := filepath.Join(t.TempDir(), "output")
	if e := os.WriteFile(path, nil, 0600); e != nil {
		t.Fatal(e)
	}
	then := time.Now().Add(-time.Hour)
	if e := os.Chtimes(path, then, then); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestNamedProcess$")
	cmd.Env = append(os.Environ(), "YOKE_NAMED_HELPER=foreman", "YOKE_TRIAL_LOG="+path)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	defer cmd.Process.Kill()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, ok := room.PeekMember("trial"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("foreman missing")
		}
	}
	for _, verb := range []string{"pause", "resume"} {
		if out, e := runTeam(t, verb, "trial"); e != nil {
			t.Fatal(out, e)
		}
		for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			st, e := foreman.NewStore("", "fixture").LoadState()
			if e == nil && st.Paused == (verb == "pause") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal(verb, e, st.Paused)
			}
		}
	}
	out, e := runTeam(t, "stop", "trial", "--now")
	if e != nil || !strings.Contains(out, "ended") {
		t.Fatal(out, e)
	}
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if out, e := runTeam(t, "status", "trial"); e != nil || !strings.Contains(out, "foreman saved") {
		t.Fatal(out, e)
	}
}

func TestNamedLiveChat(t *testing.T) {
	for _, mode := range []string{"interactive", "steward", "weave"} {
		t.Run(mode, func(t *testing.T) { livePauseTrial(t, mode) })
	}
}
func livePauseTrial(t *testing.T, mode string) {
	namedFixture(t)
	// Darwin's temporary directory plus the subtest name can already
	// exceed the 103-byte socket path limit before chat adds its suffix.
	home, err := os.MkdirTemp("/tmp", "teamctl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_ACP", "0")
	t.Setenv("BASHY_FORCE_AGENT_SHELL", "0")
	t.Setenv("YOKE_NAMED_HELPER", "chat")
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	cat := fleet.New(fleet.WithoutCloudOverlay())
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveTool(fleet.Tool{Name: "claude", Kind: fleet.ToolKindCLI, Commands: []fleet.ToolCommand{{Name: "exit", Slash: "/exit", Mode: fleet.ToolCommandTUI}}, CLI: fleet.ToolCLI{Binary: exe, Launch: fleet.ToolLaunch{Exec: "claude {prompt}", SteerExec: "claude -test.run=^TestNamedProcess$ --"}}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s, err := chat.Start(ctx, "claude", chat.SessionOptions{Mode: mode, Catalog: cat, Cwd: t.TempDir(), Prompt: "wait", OpeningSendOnce: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c, ok := room.PeekMember(s.Card())
	if !ok || c.HarnessPID <= 0 || c.HarnessPID == os.Getpid() {
		t.Fatal("unproven child")
	}
	if out, e := runTeam(t, "status", s.Card()); e != nil || !strings.Contains(out, mode+" open") {
		t.Fatal(out, e)
	}
	if out, e := runTeam(t, "pause", s.Card()); e != nil {
		t.Fatal(out, e)
	}
	for deadline := time.Now().Add(16 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		st, e := teamrun.Load()
		if e != nil {
			t.Fatal(e)
		}
		if st.Pauses[c.ID].Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child failed to acknowledge", st.Pauses)
		}
	}
	if out, e := runTeam(t, "resume", s.Card()); e != nil {
		t.Fatal(out, e)
	}
	if now, ok := room.PeekMember(c.ID); !ok || now.HarnessPID != c.HarnessPID {
		t.Fatal("session replaced")
	}
	if mode != "interactive" {
		return
	}
	out, e := runTeam(t, "stop", s.Card(), "--time=12s")
	if e != nil {
		t.Fatal(out, e)
	}
	st, e := teamrun.Load()
	if e != nil || st.Named == nil || len(st.Named.Back()) != 1 || st.Named.Back()[0].Note != "trial note" {
		t.Fatal(out, fmt.Sprint(st.Named), e)
	}
}
