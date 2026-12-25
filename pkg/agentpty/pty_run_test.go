//go:build !windows

package agentpty

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunAcceptsCommandWithoutContext(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	exit, reason, err := Run(cmd, nil, Options{Capture: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if exit != 0 || reason != "" {
		t.Fatalf("exit = %d, reason = %q; want 0 and empty", exit, reason)
	}
}

// TestRunReturnsAfterTimeLimitKill pins the rc.60 Linux-lane hang: the
// max-runtime watchdog killed the tool, but Run stayed in io.Copy on the
// PTY master and never reached cmd.Wait. Whatever keeps the master
// readable after the tree is dead — on Linux the reason was never found;
// an escaped descendant holding the slave reproduces it on every unix —
// Run must still end the session once the kill has run its course.
func TestRunReturnsAfterTimeLimitKill(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3 on this host")
	}
	dir, err := os.MkdirTemp("", "ap")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// The daemon escapes both kill vectors of killTree: it double-forks
	// (so the ps ppid walk never sees it) and sets its own group (so the
	// -pid group signal never reaches it). It keeps the session's tty —
	// its inherited stdin — open, which keeps the master read alive.
	daemon := filepath.Join(dir, "holder.py")
	pidfile := filepath.Join(dir, "holder.pid")
	if err := os.WriteFile(daemon, []byte(strings.Join([]string{
		"import os, time",
		"if os.fork() == 0:",
		"    os.setpgid(0, 0)",
		"    with open(" + strconv.Quote(pidfile) + ", \"w\") as f:",
		"        f.write(str(os.getpid()))",
		"    time.sleep(300)",
		"os._exit(0)",
	}, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidfile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	script := filepath.Join(dir, "blocked-tool")
	body := "#!/bin/sh\n" + py + " " + daemon + " &\nIFS= read -r never\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Dir = dir

	type runResult struct {
		exit   int
		reason string
		err    error
	}
	done := make(chan runResult, 1)
	go func() {
		exit, reason, err := Run(cmd, nil, Options{Capture: true, MaxRuntime: 8 * time.Second})
		done <- runResult{exit, reason, err}
	}()
	// The daemon must hold the slave BEFORE the time limit fires, or the
	// run ends the ordinary way and the test would pass vacuously.
	deadline := time.Now().Add(6 * time.Second)
	for {
		if _, err := os.Stat(pidfile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon never armed: holder.pid missing")
		}
		time.Sleep(20 * time.Millisecond)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Run: err=%v", r.err)
		}
		if r.reason == "" {
			t.Fatalf("Run: exit=%d with no kill reason; want the max-runtime kill recorded", r.exit)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after the time-limit kill: it stayed blocked on the PTY master while an escaped process held the slave")
	}
}
