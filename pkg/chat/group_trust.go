package chat

import (
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/qiangli/yoke/pkg/agentpty"
)

// ErrPermissionRequired reports that a turn stopped because the agent asked
// for workspace trust or another interactive permission while automatic trust
// setup and approval are disabled (for example, read-only group chat turns).
var ErrPermissionRequired = errors.New("chat: permission required")

// permissionPromptWatcher inspects live agent output when automatic trust and
// approval are disabled. The first recognized trust or permission prompt stops
// forwarding bytes downstream (so sensitive prompt details never enter live
// views or transcripts) and invokes onTrigger to end the turn immediately.
type permissionPromptWatcher struct {
	mu        sync.Mutex
	tail      string
	triggered bool
	onTrigger func()
}

func newPermissionPromptWatcher(onTrigger func()) *permissionPromptWatcher {
	return &permissionPromptWatcher{onTrigger: onTrigger}
}

func (w *permissionPromptWatcher) Triggered() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.triggered
}

func (w *permissionPromptWatcher) wrap(dst io.Writer) io.Writer {
	if w == nil {
		return dst
	}
	return &permissionPromptSink{w: w, dst: dst}
}

type permissionPromptSink struct {
	w   *permissionPromptWatcher
	dst io.Writer
}

func (s *permissionPromptSink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.w.observe(string(p)) {
		return len(p), nil
	}
	return s.dst.Write(p)
}

func (w *permissionPromptWatcher) observe(chunk string) bool {
	w.mu.Lock()
	if w.triggered {
		w.mu.Unlock()
		return true
	}
	w.tail += chunk
	if i := strings.LastIndex(w.tail, "\x1b[2J"); i >= 0 {
		w.tail = w.tail[i+4:]
	}
	const limit = 8 << 10
	if len(w.tail) > limit {
		w.tail = w.tail[len(w.tail)-limit:]
	}
	hit := isPermissionPrompt(w.tail)
	var cb func()
	if hit {
		w.triggered = true
		cb = w.onTrigger
	}
	w.mu.Unlock()
	if cb != nil {
		cb()
	}
	return hit
}

func isPermissionPrompt(tail string) bool {
	v := agentpty.VisibleDialogGate(tail)
	switch v.Kind {
	case agentpty.GateTrust, agentpty.GateApproval:
		return true
	case agentpty.GateHuman:
		if strings.Contains(strings.ToLower(v.Signature), "permission") {
			return true
		}
	}
	if w, ok := agentpty.ParseWait(tail); ok && (w.Permission || w.Kind == agentpty.WaitKindPermission) {
		return true
	}
	return false
}
