package acp

import (
	"fmt"
	"strings"
	"sync"
)

// stderrTail keeps the last bytes an agent wrote to stderr. An agent that dies
// at startup says why there (no login, no model); the protocol only reports
// that the peer is gone.
type stderrTail struct {
	mu  sync.Mutex
	buf []byte
}

const stderrTailSize = 2048

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if n := len(t.buf) - stderrTailSize; n > 0 {
		t.buf = append(t.buf[:0], t.buf[n:]...)
	}
	return len(p), nil
}

// explain adds what the agent said to an error.
func (t *stderrTail) explain(err error) error {
	if t == nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	said := strings.TrimSpace(string(t.buf))
	if said == "" {
		return err
	}
	return fmt.Errorf("%w; the agent said: %s", err, said)
}
