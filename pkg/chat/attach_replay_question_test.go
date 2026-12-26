//go:build !windows

package chat

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

type answering struct {
	out *lockedBuilder
	in  io.Writer
}

func (a answering) Write(p []byte) (int, error) {
	n, e := a.out.Write(p)
	if strings.Contains(string(p), "\x1b[c") {
		go a.in.Write([]byte("\x1b[?62;4c"))
	}
	return n, e
}

func TestAttachControlOldQuestionIsNotTyped(t *testing.T) {
	stubControlTerminal(t, 80, 24)
	c, _ := fixtureSession(t, "/bin/cat")
	defer func() {
		if p, e := os.FindProcess(c.PID); e == nil {
			p.Kill()
		}
	}()
	session := c.LogPath
	c.LogPath += ".cap"
	os.WriteFile(c.LogPath, []byte("\x1b[c"+strings.Repeat("x", 400<<10)+"\r\nLATEST"), 0600)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, w := io.Pipe()
	defer w.Close()
	out := &lockedBuilder{}
	go AttachControlTo(ctx, r, answering{out, w}, io.Discard, c)
	waitContains(t, out, "LATEST")
	time.Sleep(1500 * time.Millisecond)
	if b, _ := os.ReadFile(session); strings.Contains(string(b), "62;4c") {
		t.Fatalf("stray answer typed into the agent: %q", b[max(0, len(b)-60):])
	}
}
