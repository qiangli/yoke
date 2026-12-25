//go:build !windows

package agentpty

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// End to end through Run: the tool is given its instruction over the control
// socket, and only THEN draws a trust-shaped screen. The next thing it reads
// must be the caller's next line, not a "1" from the tap.
func TestRunDoesNotAnswerTrustTextAfterFirstInput(t *testing.T) {
	// Not t.TempDir(): its path is too long for a unix socket on macOS, and the
	// socket is the control channel a real session uses.
	dir, err := os.MkdirTemp("", "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	script := filepath.Join(dir, "fake-tool")
	out := filepath.Join(dir, "read")
	// The empty-line skip is for the second Enter every steer gets.
	body := "#!/bin/sh\nIFS= read -r first\nprintf 'Do you trust this directory?\\n1. Yes\\n'\n" +
		"second=\nwhile [ -z \"$second\" ]; do IFS= read -r second || break; done\n" +
		"printf '%s|%s' \"$first\" \"$second\" > \"$1\"\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "c.sock")
	// The delivery loop retries each line until the SESSION ends, not
	// until a fixed 5 s window closes: under load the control socket can
	// appear later than that, the first line was lost, the tool consumed
	// the second as its first and the run ended at the time limit (the
	// rc.60 hang's entry: "the tool did not get both lines in 20 s").
	// Run's own MaxRuntime bounds the loop.
	session := make(chan struct{})
	go func() {
		for _, line := range []string{"go", "done"} {
			for {
				select {
				case <-session:
					return
				default:
				}
				if BrokerSay(sock, line) == nil {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			// Long enough for a stray "1" to be typed ahead of "done".
			time.Sleep(time.Second)
		}
	}()
	exit, reason, err := Run(exec.Command(script, out), io.Discard, Options{
		CtlSock: sock, Capture: true, MaxRuntime: 20 * time.Second,
	})
	close(session)
	if err != nil || exit != 0 || reason != "" {
		t.Fatalf("Run: exit=%d reason=%q err=%v", exit, reason, err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "go|done" {
		t.Fatalf("tool read %q, want %q — the tap typed at a working session", got, "go|done")
	}
}
