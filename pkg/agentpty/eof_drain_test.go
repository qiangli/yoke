//go:build !windows

package agentpty

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRunCapturesLargeOutputAndExits verifies that decoupling cmd.Wait() from
// io.Copy with a bounded drain still delivers every byte printed by a child
// that emits a large burst and exits immediately.
func TestRunCapturesLargeOutputAndExits(t *testing.T) {
	// 5000 lines * ~50 bytes ~= 250 KB.
	cmd := exec.Command("sh", "-c", "i=1; while [ $i -le 5000 ]; do printf 'LINE-%05d-0123456789012345678901234567890123456789\\n' $i; i=$((i+1)); done")
	var buf bytes.Buffer
	exit, reason, err := Run(cmd, &buf, Options{Capture: true, MaxRuntime: 15 * time.Second})
	if err != nil || exit != 0 || reason != "" {
		t.Fatalf("Run: exit=%d reason=%q err=%v", exit, reason, err)
	}
	out := buf.String()
	for _, want := range []string{"LINE-00001-", "LINE-02500-", "LINE-05000-"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in captured output (len=%d)", want, len(out))
		}
	}
	if got := strings.Count(out, "LINE-"); got != 5000 {
		t.Fatalf("captured %d lines, want 5000", got)
	}
}

// TestRunReturnsPromptlyWhenGrandchildHoldsTTY verifies Run does not hang
// indefinitely waiting for PTY master EOF after the direct child exits.
func TestRunReturnsPromptlyWhenGrandchildHoldsTTY(t *testing.T) {
	start := time.Now()
	cmd := exec.Command("sh", "-c", "echo FIRST; (sleep 10) & echo LAST; exit 0")
	var buf bytes.Buffer
	exit, reason, err := Run(cmd, &buf, Options{Capture: true, MaxRuntime: 15 * time.Second})
	elapsed := time.Since(start)
	if err != nil || exit != 0 || reason != "" {
		t.Fatalf("Run: exit=%d reason=%q err=%v", exit, reason, err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Run took %s after child exited, want bounded drain (<3s)", elapsed)
	}
	if !strings.Contains(buf.String(), "FIRST") || !strings.Contains(buf.String(), "LAST") {
		t.Fatalf("missing output: %q", buf.String())
	}
}

type slowWriter struct {
	buf    bytes.Buffer
	delay  time.Duration
	writes int
}

func (s *slowWriter) Write(p []byte) (int, error) {
	s.writes++
	time.Sleep(s.delay)
	return s.buf.Write(p)
}

// TestRunDrainsSlowSinkWithoutLoss reproduces a slow consumer where draining
// takes longer than the quiet spell: a fixed total deadline drops lines and
// can race flush(), while a silence-bounded drain waits for active writes and
// delivers every line with exit code 3.
func TestRunDrainsSlowSinkWithoutLoss(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "seq 1 1000; exit 3")
	sw := &slowWriter{delay: 100 * time.Millisecond}
	exit, reason, err := Run(cmd, sw, Options{Capture: true, MaxRuntime: 15 * time.Second})
	if err != nil || exit != 3 || reason != "" {
		t.Fatalf("Run: exit=%d reason=%q err=%v", exit, reason, err)
	}
	out := sw.buf.String()
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out, "\r\n", "\n")), "\n")
	if len(lines) != 1000 {
		t.Fatalf("captured %d/1000 lines from slow sink (writes=%d len=%d)", len(lines), sw.writes, len(out))
	}
}
