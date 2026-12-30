package chat

import (
	"context"
	"github.com/qiangli/yoke/pkg/room"
	"io"
	"os"
	"sync"
)

type captureKey struct{}

// Keep only a private, bounded tail for the life of a one-shot. A display
// failure must never interrupt the command or alter its normal output.
type taskCapture struct {
	mu   sync.Mutex
	file *os.File
	tail []byte
}

func newTaskCapture() (*taskCapture, error) {
	if err := os.MkdirAll(room.Dir(), 0700); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(room.Dir(), "task-*")
	return &taskCapture{file: f}, err
}
func (c *taskCapture) close() { c.file.Close(); os.Remove(c.file.Name()) }
func (c *taskCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	const limit = 32 << 10
	n := len(p)
	p = p[max(0, n-limit):]
	if excess := len(c.tail) + len(p) - limit; excess > 0 {
		c.tail = c.tail[:copy(c.tail, c.tail[excess:])]
	}
	c.tail = append(c.tail, p...)
	if _, err := c.file.WriteAt(c.tail, 0); err == nil {
		_ = c.file.Truncate(int64(len(c.tail)))
	}
	return n, nil
}
func captureOutput(ctx context.Context, w io.Writer) io.Writer {
	if c, ok := ctx.Value(captureKey{}).(*taskCapture); ok && w != nil {
		return io.MultiWriter(w, c)
	}
	return w
}
