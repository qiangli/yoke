package chat

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/qiangli/yoke/pkg/room"
)

type captureKey struct{}

// Keep only a private, bounded tail for one live launch. A display
// failure must never interrupt the command or alter its normal output.
type taskCapture struct {
	mu          sync.Mutex
	file        *os.File
	path        string
	limit, size int
}

// Include the writer PID in both generations. A killed process cannot
// run close. Leave legacy files without ownership evidence alone.
func capturePattern() string {
	return "task-live-" + strconv.Itoa(os.Getpid()) + "-*"
}

func reapTaskCaptures(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		rest, ok := strings.CutPrefix(e.Name(), "task-live-")
		if !ok || !e.Type().IsRegular() {
			continue
		}
		raw, suffix, ok := strings.Cut(rest, "-")
		if !ok {
			continue
		}
		if _, err := strconv.ParseUint(suffix, 10, 32); err != nil {
			continue
		}
		pid, err := strconv.Atoi(raw)
		if err == nil && pid > 0 && !room.PidAlive(pid) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func newTaskCapture() (*taskCapture, error) {
	if err := os.MkdirAll(room.Dir(), 0700); err != nil {
		return nil, err
	}
	reapTaskCaptures(room.Dir())
	f, err := os.CreateTemp(room.Dir(), capturePattern())
	if err != nil {
		return nil, err
	}
	return &taskCapture{file: f, path: f.Name(), limit: 32 << 10}, nil
}

func (c *taskCapture) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.file.Close()
	c.file = nil
	os.Remove(c.path)
}

// Use the same private, launch-specific stream for managed sessions. The
// browser creates its terminal on demand. No second reader of the PTY is
// needed and the runner still owns the keyboard and the conversation.
func (s *Session) captureScreen(card *room.Card) {
	c, err := newTaskCapture()
	if err != nil {
		return
	}
	c.limit = ViewerCaptureLimit
	card.LogPath = c.file.Name()
	s.mu.Lock()
	s.screen = c
	s.mu.Unlock()
}

func (s *Session) closeScreen() {
	s.mu.Lock()
	c := s.screen
	s.screen = nil
	s.mu.Unlock()
	if c != nil {
		c.close()
	}
}

func (c *taskCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if c.file == nil {
		return n, nil
	}
	if c.size+n <= c.limit {
		written, _ := c.file.Write(p)
		c.size += written
		return n, nil
	}
	// A tail rewritten at the same length would leave a live viewer stuck
	// forever at EOF. Rotate atomically so Capture resets its offset.
	path := c.path
	next, err := os.CreateTemp(filepath.Dir(path), capturePattern())
	if err != nil {
		return n, nil
	}
	defer func() {
		if c.file != next {
			next.Close()
			os.Remove(next.Name())
		}
	}()
	p = p[max(0, n-c.limit):]
	keep := min(c.size, c.limit/2, c.limit-len(p))
	if _, err = io.CopyN(next, io.NewSectionReader(c.file, int64(c.size-keep), int64(keep)), int64(keep)); err != nil {
		return n, nil
	}
	if _, err = next.Write(p); err != nil {
		return n, nil
	}
	if err = os.Rename(next.Name(), path); err != nil {
		return n, nil
	}
	c.file.Close()
	c.file = next
	c.size = keep + len(p)
	return n, nil
}

func captureOutput(ctx context.Context, w io.Writer) io.Writer {
	if c, ok := ctx.Value(captureKey{}).(*taskCapture); ok && w != nil {
		return io.MultiWriter(w, c)
	}
	return w
}
