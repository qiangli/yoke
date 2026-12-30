// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

// Terminal waits appear in Needs you and chat. Only the terminal accepts answers.

var (
	waitStillFor = 3 * time.Second
	waitQuietFor = 2 * time.Minute
)

type waitTracker struct {
	mu   sync.Mutex
	seen map[string]waitSeen
}

type waitSeen struct {
	key   string
	since time.Time
}

// observe records the session's current bottom screen and returns when
// that exact screen first appeared. Keep the same instant for both reads.
func (t *waitTracker) observe(session, screen string, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.seen == nil {
		t.seen = map[string]waitSeen{}
	}
	s, ok := t.seen[session]
	if !ok || s.key != screen {
		t.seen[session] = waitSeen{key: screen, since: now}
		return now
	}
	return s.since
}

func (t *waitTracker) prune(live map[string]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k := range t.seen {
		if !live[k] {
			delete(t.seen, k)
		}
	}
}

// readWaitTail reads the bottom of one session's capture, cut the way
// the gate classifiers cut it.
func readWaitTail(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	const tailCap = 32 << 10
	if st.Size() > tailCap {
		if _, err := f.Seek(st.Size()-tailCap, io.SeekStart); err != nil {
			return "", err
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return "", err
	}
	if i := bytes.LastIndex(b, []byte("\x1b[2J")); i >= 0 {
		b = b[i+4:]
	}
	return string(b), nil
}

func waitAgentName(seat meet.TodaySeat) string {
	if seat.Name != "" {
		return seat.Name
	}
	return "Agent"
}

// Both Needs reads apply the same terminal rights before exposing a
// terminal wait, including its session key and light summary.
func (s *server) visibleWaits(r *http.Request, now time.Time) []needView {
	waits := s.terminalWaits(now)
	visible := waits[:0]
	for _, w := range waits {
		card, ok := meet.TodayWindow(w.SessionKey)
		if !ok || !s.canWriteTerminal(r, card) {
			continue
		}
		visible = append(visible, w)
	}
	return visible
}

// terminalWaits is the board's terminal entries for this moment: one per
// live session whose screen has stood still at a recognised prompt, plus
// one quiet entry per live session still past the quiet bound with no
// prompt and no finished turn. Reading a capture never types anything.
func (s *server) terminalWaits(now time.Time) []needView {
	seats, err := meet.TodaySeats()
	if err != nil {
		return nil
	}
	live := map[string]bool{}
	var out []needView
	for _, seat := range seats {
		if !seat.Live || seat.SessionKey == "" {
			continue
		}
		card := seat.Window()
		if card.LogPath == "" || !terminalAccess(card).Watch {
			continue
		}
		live[seat.SessionKey] = true
		tail, err := readWaitTail(card.LogPath)
		if err != nil || strings.TrimSpace(agentpty.ScreenText(tail)) == "" {
			continue
		}
		created := s.waits.observe(seat.SessionKey, agentpty.WaitScreenKey(tail), now)
		still := now.Sub(created)
		name := waitAgentName(seat)
		if p, ok := agentpty.ParseWait(tail); ok {
			if still < waitStillFor {
				continue
			}
			out = append(out, waitNeedView(seat, name, p, created, now))
			continue
		}
		if still < waitQuietFor || agentpty.IsComposerScreen(tail) {
			continue
		}
		minutes := int(still / time.Minute)
		if minutes < 1 {
			minutes = 1
		}
		word := "minutes"
		if minutes == 1 {
			word = "minute"
		}
		quietID := waitID(seat.SessionKey, fmt.Sprintf("quiet.%d", created.UnixNano()))
		out = append(out, needView{
			ID: quietID, Short: quietID[:min(8, len(quietID))],
			Kind: "waiting", Title: fmt.Sprintf("%s has been quiet for %d %s; look at its terminal", name, minutes, word),
			State: "open", Urgency: "high",
			Created: created, AgeSeconds: int(now.Sub(created).Seconds()),
			WaitKind: "quiet", SessionKey: seat.SessionKey, WaitAgent: name,
		})
	}
	s.waits.prune(live)
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

func waitNeedView(seat meet.TodaySeat, name string, p agentpty.WaitPrompt, created, now time.Time) needView {
	// Repeating the same question after a screen change is a new arrival.
	fingerprint := fmt.Sprintf("%s.%d", p.Fingerprint(), created.UnixNano())
	id := waitID(seat.SessionKey, fingerprint)
	v := needView{
		ID: id, Short: id[:min(8, len(id))],
		Kind: "waiting", State: "open", Urgency: "high",
		Created: created, AgeSeconds: int(now.Sub(created).Seconds()),
		WaitKind: string(p.Kind), SessionKey: seat.SessionKey, WaitAgent: name,
	}
	if p.Sensitive || p.Kind == agentpty.WaitKindSignIn {
		v.Title = name + " needs a sign-in"
	} else {
		v.Title = name + " waits for your answer"
		v.NeedContext.Description = p.Question
	}
	return v
}

// waitID names one shown prompt. The fingerprint rides in the ID, so a
// changed prompt is a different entry and the old one simply leaves.
func waitID(sessionKey, fingerprint string) string {
	return "wait-" + sessionKey + "-" + fingerprint
}

// canWriteTerminal is the terminal's own write check, reused unchanged:
// a paired phone that may hold this terminal's keyboard, or the
// signed-in local owner who may open it.
func (s *server) canWriteTerminal(r *http.Request, card room.Card) bool {
	if !terminalAccess(card).Control {
		return false
	}
	if _, phone := s.phoneViewer(r, false); phone {
		return true
	}
	return s.localViewer(r, false)
}
