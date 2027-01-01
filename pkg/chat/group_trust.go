package chat

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/qiangli/yoke/pkg/agentpty"
)

// ErrPermissionRequired reports that a turn stopped because the agent asked
// for workspace trust or another interactive permission while automatic trust
// setup and approval are disabled (for example, read-only group chat turns).
var ErrPermissionRequired = errors.New("chat: permission required")

var (
	permPromptHookMu sync.Mutex
	permPromptHook   func(stream, tail string)
)

// SetPermissionPromptTestHook installs an in-memory test-only callback invoked
// when a NoTrust one-shot turn stops on a permission prompt, receiving the
// stream name ("stdout", "stderr", or "pty") and the matched prompt tail for
// scratch diagnosis only. Production code never sets this hook and never writes
// blocked prompt text to transcripts, live views, or product logs.
func SetPermissionPromptTestHook(fn func(stream, tail string)) func() {
	permPromptHookMu.Lock()
	prev := permPromptHook
	permPromptHook = fn
	permPromptHookMu.Unlock()
	return func() {
		permPromptHookMu.Lock()
		permPromptHook = prev
		permPromptHookMu.Unlock()
	}
}

// permissionPromptWatcher inspects live agent output when automatic trust and
// approval are disabled. The first recognized interactive trust or permission
// prompt stops forwarding bytes downstream (so sensitive prompt details never
// enter live views or transcripts) and invokes onTrigger to end the turn
// immediately. Each stream (stdout/pty vs stderr) maintains its own tail buffer
// so concurrent writes never splice a JSON stream event with stderr text.
type permissionPromptWatcher struct {
	mu        sync.Mutex
	tails     [2]string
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
	return w.wrapStream(dst, "stdout", 0)
}

func (w *permissionPromptWatcher) wrapStream(dst io.Writer, stream string, idx int) io.Writer {
	if w == nil {
		return dst
	}
	return &permissionPromptSink{w: w, dst: dst, stream: stream, idx: idx}
}

type permissionPromptSink struct {
	w      *permissionPromptWatcher
	dst    io.Writer
	stream string
	idx    int
}

func (s *permissionPromptSink) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if s.w.observe(s.idx, s.stream, string(p)) {
		return len(p), nil
	}
	return s.dst.Write(p)
}

func (w *permissionPromptWatcher) observe(idx int, stream, chunk string) bool {
	w.mu.Lock()
	if w.triggered {
		w.mu.Unlock()
		return true
	}
	if idx < 0 || idx >= len(w.tails) {
		idx = 0
	}
	tail := w.tails[idx] + chunk
	if i := strings.LastIndex(tail, "\x1b[2J"); i >= 0 {
		tail = tail[i+4:]
	}
	const limit = 16 << 10
	if len(tail) > limit {
		tail = tail[len(tail)-limit:]
	}
	w.tails[idx] = tail
	hit := isPermissionPrompt(tail)
	var cb func()
	var matched string
	if hit {
		w.triggered = true
		cb = w.onTrigger
		matched = tail
	}
	w.mu.Unlock()
	if hit {
		permPromptHookMu.Lock()
		hook := permPromptHook
		permPromptHookMu.Unlock()
		if hook != nil {
			hook(stream, matched)
		}
		if cb != nil {
			cb()
		}
	}
	return hit
}

var (
	permNumberedOptionRE = regexp.MustCompile(`^\s*(?:[❯›>➤●]\s*)?\d+[.)]\s+\S`)
	permCursorOptionRE   = regexp.MustCompile(`^\s*[❯›➤●]\s*(?:[-•]\s+)?\S`)
	permBulletOptionRE   = regexp.MustCompile(`^\s*[-•]\s+\S`)
	permYesNoTagRE       = regexp.MustCompile(`(?i)[\(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[\)\]]`)
	permFooterLineRE     = regexp.MustCompile(`(?i)^(?:enter to confirm|esc to cancel|use enter to select|press enter to continue|\(use enter)`)
)

// nonJSONPromptTail filters out structured JSON event envelopes (such as Claude
// stream-json tool_result / permission_denials or AGY step_update records) so a
// refused tool invocation in structured transport is never mistaken for an
// interactive permission prompt (A-258).
func nonJSONPromptTail(tail string) string {
	lines := strings.Split(tail, "\n")
	kept := make([]string, 0, len(lines))
	for i, line := range lines {
		plain := strings.TrimSpace(agentpty.ScreenText(line))
		if strings.HasPrefix(plain, "{") {
			if json.Valid([]byte(plain)) || (i == len(lines)-1 && strings.HasPrefix(plain, `{"`)) {
				continue
			}
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// hasInteractivePromptShape reports whether cleaned text carries an interactive
// approval structure (a numbered choice menu, a cursor-selected option list, an
// inline [y/n] prompt tag, or a confirmation footer). Requiring prompt shape
// keeps plain-text blocked-tool notices and assistant prose from discarding a
// valid one-shot answer (A-258).
func hasInteractivePromptShape(tail string) bool {
	numbered := 0
	bullets := 0
	hasCursor := false
	for _, raw := range strings.Split(tail, "\n") {
		line := strings.TrimSpace(strings.Trim(strings.TrimSpace(agentpty.ScreenText(raw)), "│┃║╭╮╰╯─━┌┐└┘├┤┬┴┼"))
		if line == "" {
			continue
		}
		if permYesNoTagRE.MatchString(line) || permFooterLineRE.MatchString(line) {
			return true
		}
		if permNumberedOptionRE.MatchString(line) {
			numbered++
			continue
		}
		if permCursorOptionRE.MatchString(line) {
			hasCursor = true
			bullets++
			continue
		}
		if permBulletOptionRE.MatchString(line) {
			bullets++
		}
	}
	return numbered >= 2 || (hasCursor && bullets >= 2)
}

func isPermissionPrompt(tail string) bool {
	cleaned := nonJSONPromptTail(tail)
	if strings.TrimSpace(cleaned) == "" {
		return false
	}
	v := agentpty.VisibleDialogGate(cleaned)
	switch v.Kind {
	case agentpty.GateTrust:
		return true
	case agentpty.GateApproval:
		if hasInteractivePromptShape(cleaned) {
			return true
		}
	case agentpty.GateHuman:
		if strings.Contains(strings.ToLower(v.Signature), "permission") && hasInteractivePromptShape(cleaned) {
			return true
		}
	}
	if w, ok := agentpty.ParseWait(cleaned); ok && (w.Permission || w.Kind == agentpty.WaitKindPermission) {
		if w.Gate != agentpty.GateApproval || hasInteractivePromptShape(cleaned) {
			return true
		}
	}
	return false
}
