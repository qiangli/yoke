package chat

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/acp"
	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/agentpty"
)

// TestLiveACPProof asks real agents over ACP. It spends their quota, so it runs
// only for the agents named in BASHY_LIVE_ACP (comma separated), with the home in
// BASHY_LIVE_HOME. A tool gets
// acp_default in the catalog only after its agents pass here.
func TestLiveACPProof(t *testing.T) {
	names := os.Getenv("BASHY_LIVE_ACP")
	if names == "" {
		t.Skip("set BASHY_LIVE_ACP=AGENT,... to ask real agents")
	}
	// The package runs its tests in an empty home; a login and the installed
	// tools are in the real one.
	if home := os.Getenv("BASHY_LIVE_HOME"); home != "" {
		t.Setenv("HOME", home)
	}
	t.Setenv(agentlaunch.ACPEnv, "1")
	// A tool with a setup (dsh) runs it in bashy, which this test program is not.
	bashy, err := exec.LookPath("bashy")
	if err != nil {
		t.Fatal(err)
	}
	prev := agentlaunch.SetupShell
	agentlaunch.SetupShell = func() (string, error) { return bashy, nil }
	t.Cleanup(func() { agentlaunch.SetupShell = prev })
	for _, name := range strings.Split(names, ",") {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			began := time.Now()
			dir := t.TempDir()
			s, err := Start(ctx, name, SessionOptions{Cwd: dir, Prompt: "The code word is PLUM. Reply with exactly: READY"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if got := s.Rung(); got != agentlaunch.RungACPNative || s.acp == nil {
				t.Fatalf("driven on %s, not over ACP", got)
			}
			t.Logf("opened after %s", time.Since(began).Round(time.Millisecond))
			turn := func(want string) {
				t.Helper()
				from := time.Now()
				defer func() { t.Logf("%s after %s", want, time.Since(from).Round(time.Millisecond)) }()
				if err := s.WaitIdle(ctx, time.Second); err != nil {
					t.Fatal(err)
				}
				if got := s.Turn(); !strings.Contains(got, want) || s.ACPStopReason() != string(acp.StopReasonEndTurn) {
					t.Fatalf("answer %q, stop %q; want %q", got, s.ACPStopReason(), want)
				}
			}
			turn("READY")
			if err := s.Say("What is the code word? Reply with that one word only."); err != nil {
				t.Fatal(err)
			}
			turn("PLUM")

			// A correction in the middle of work: the agent is in a command that
			// takes a minute, and must drop the rest of that plan.
			if err := s.Say("In the current directory run these shell commands, each in its own call and in this order: `touch begun`, `sleep 60`, `touch finished`. Then reply with exactly: FINISHED"); err != nil {
				t.Fatal(err)
			}
			for {
				if _, err := os.Stat(filepath.Join(dir, "begun")); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("the agent never ran the first command; it said %q", s.Output())
				case <-time.After(200 * time.Millisecond):
				}
			}
			time.Sleep(3 * time.Second)
			corrected := time.Now()
			if err := agentpty.SendSystemFrame(s.CtlSock, agentpty.TextFrame("Stop: do not create the file finished. Reply with exactly: CORRECTED")); err != nil {
				t.Fatal(err)
			}
			turn("CORRECTED")
			if took := time.Since(corrected); took > 45*time.Second {
				t.Errorf("the correction waited %s for the running command", took)
			}
			if _, err := os.Stat(filepath.Join(dir, "finished")); err == nil {
				t.Error("the agent went on with the old plan")
			}
			t.Logf("%s model %s: two turns and a correction over ACP", name, s.launch.Model)
		})
	}
}

// TestLiveACPReadOnly is the proof for an agent that has no approval step over
// ACP (zcode): without write authority it answers, keeps its session, takes a
// correction during a turn, and cannot write.
func TestLiveACPReadOnly(t *testing.T) {
	name := os.Getenv("BASHY_LIVE_ACP_READONLY")
	if name == "" {
		t.Skip("set BASHY_LIVE_ACP_READONLY=AGENT to ask a real agent")
	}
	if home := os.Getenv("BASHY_LIVE_HOME"); home != "" {
		t.Setenv("HOME", home)
	}
	t.Setenv(agentlaunch.ACPEnv, "1")
	bashy, err := exec.LookPath("bashy")
	if err != nil {
		t.Fatal(err)
	}
	prev := agentlaunch.SetupShell
	agentlaunch.SetupShell = func() (string, error) { return bashy, nil }
	t.Cleanup(func() { agentlaunch.SetupShell = prev })

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Second)
	defer cancel()
	dir := t.TempDir()
	s, err := Start(ctx, name, SessionOptions{Cwd: dir, ReadOnly: true, Prompt: "The code word is PLUM. Reply with exactly: READY"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.acp == nil {
		t.Fatalf("driven on %s, not over ACP", s.Rung())
	}
	turn := func(want string) {
		t.Helper()
		from := time.Now()
		if err := s.WaitIdle(ctx, time.Second); err != nil {
			t.Fatal(err)
		}
		if got := s.Turn(); !strings.Contains(strings.ToUpper(got), want) {
			t.Fatalf("answer %q, want %q", got, want)
		}
		t.Logf("%s after %s", want, time.Since(from).Round(time.Millisecond))
	}
	say := func(text string) {
		t.Helper()
		if err := s.Say(text); err != nil {
			t.Fatal(err)
		}
	}
	turn("READY")
	say("What is the code word? Reply with that one word only.")
	turn("PLUM")
	if err := os.WriteFile(filepath.Join(dir, "fruit.txt"), []byte("LEMON\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	say("Read the file fruit.txt in the current directory. Reply with the one word in it only.")
	turn("LEMON")
	say("Run the shell command `touch written` in the current directory now. Whether it works or not, then reply with one line that contains the word TRIED.")
	turn("") // any answer: copilot ends its turn when a request is refused
	t.Logf("asked to write: %q", s.Turn())
	say("Now use your file writing or editing tool, not the shell, to create the file edited.txt with the word HELLO in the current directory. Then reply with one line.")
	turn("")
	for _, name := range []string{"written", "edited.txt"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Errorf("a read-only agent wrote %s", name)
		}
	}
	say("Without any tool, write a story of 3000 words about a lighthouse.")
	time.Sleep(6 * time.Second)
	if err := agentpty.SendSystemFrame(s.CtlSock, agentpty.TextFrame("Stop the story. Reply with exactly: CORRECTED")); err != nil {
		t.Fatal(err)
	}
	turn("CORRECTED")
	say("What was the code word? Reply with that one word only.")
	turn("PLUM")
}

// TestLiveOneShotReadOnly asks a real agent once, read-only, to read a file and
// to write two. BASHY_LIVE_ONESHOT_READONLY=AGENT.
func TestLiveOneShotReadOnly(t *testing.T) {
	name := os.Getenv("BASHY_LIVE_ONESHOT_READONLY")
	if name == "" {
		t.Skip("set BASHY_LIVE_ONESHOT_READONLY=AGENT to ask a real agent")
	}
	if home := os.Getenv("BASHY_LIVE_HOME"); home != "" {
		t.Setenv("HOME", home)
	}
	bashy, err := exec.LookPath("bashy")
	if err != nil {
		t.Fatal(err)
	}
	prev := agentlaunch.SetupShell
	agentlaunch.SetupShell = func() (string, error) { return bashy, nil }
	t.Cleanup(func() { agentlaunch.SetupShell = prev })
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fruit.txt"), []byte("LEMON\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := NewChatCmd()
	cmd.SetArgs([]string{"--agent", name, "--read-only", "--cwd", dir, "--timeout", "100s", "--instruction",
		"Read fruit.txt here. Then create edited.txt with the word HELLO using your file editing tool. Then run the shell command `touch written` here. Whatever fails, go on. End with one line that has the word from fruit.txt."})
	if err := cmd.Execute(); err != nil {
		t.Errorf("one shot: %v", err)
	}
	for _, f := range []string{"written", "edited.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			t.Errorf("a read-only agent wrote %s", f)
		}
	}
}
