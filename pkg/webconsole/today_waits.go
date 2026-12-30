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
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
)

// A terminal wait is an agent stopped at its own screen prompt (VESNA-8,
// today-chat A-190..A-194). It rides the one Needs you list and the one
// answer endpoint: the board carries it as a needView with wait_kind set,
// the chat alert announces it like any new question, and answering it
// types through the same keyboard lease the terminal viewer uses. There
// is no second store and no second prompt parser — agentpty.ParseWait
// reads the screen, this file only watches stillness and types answers.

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
// permission question, including its session key and light summary.
func (s *server) visibleWaits(r *http.Request, now time.Time) []needView {
	waits := s.terminalWaits(now)
	visible := waits[:0]
	for _, w := range waits {
		if w.WaitKind == string(agentpty.WaitKindPermission) {
			card, ok := meet.TodayWindow(w.SessionKey)
			if !ok || !s.canWriteTerminal(r, card) {
				continue
			}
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
		quietID := waitID(seat.SessionKey, "quiet-"+agentpty.WaitScreenKey(tail))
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
	fingerprint := p.Fingerprint()
	// Repeating the same permission after a screen change is a new arrival.
	// It has no chat answer, so its ID need not be a writable fingerprint.
	if p.Kind == agentpty.WaitKindPermission {
		fingerprint = fmt.Sprintf("%s.%d", fingerprint, created.UnixNano())
	}
	id := waitID(seat.SessionKey, fingerprint)
	v := needView{
		ID: id, Short: id[:min(8, len(id))],
		Kind: "waiting", State: "open", Urgency: "high",
		Created: created, AgeSeconds: int(now.Sub(created).Seconds()),
		WaitKind: string(p.Kind), SessionKey: seat.SessionKey, WaitAgent: name,
		Fingerprint: p.Fingerprint(),
	}
	switch p.Kind {
	case agentpty.WaitKindSignIn:
		v.Title = name + " needs a sign-in"
	case agentpty.WaitKindPermission:
		v.Title = name + " waits for your answer"
		v.NeedContext.Description = p.Question
	default:
		v.Title = name + " waits for your answer"
		v.NeedContext.Description = p.Question
		for _, c := range p.Choices {
			v.Options = append(v.Options, ask.ApprovalOption{ID: c.ID, Name: c.Label})
		}
	}
	return v
}

// waitID names one shown prompt. The fingerprint rides in the ID, so a
// changed prompt is a different entry and the old one simply leaves.
func waitID(sessionKey, fingerprint string) string {
	return "wait-" + sessionKey + "-" + fingerprint
}

func parseWaitID(id string) (sessionKey, fingerprint string, ok bool) {
	rest, found := strings.CutPrefix(id, "wait-")
	if !found || rest == "" {
		return "", "", false
	}
	i := strings.LastIndex(rest, "-")
	if i <= 0 || i == len(rest)-1 {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

// waitTypeKeys types one answer through the terminal's own keyboard
// lease — the route the Today viewer takes — and gives the lease back.
// A seam so tests record the keys instead of holding a real terminal.
var waitTypeKeys = func(card room.Card, keys []byte) error {
	kb, err := chat.TakeKeyboard(card, viewerHolder)
	if err != nil {
		return err
	}
	if err := kb.WriteKeysUntil(keys, time.Now().Add(time.Second)); err != nil {
		kb.Close()
		return err
	}
	if err := kb.Release(); err != nil {
		return kb.Close()
	}
	return nil
}

// canWriteTerminal is the terminal's own write check, reused unchanged:
// a paired phone that may hold this terminal's keyboard, or the
// signed-in local owner who may open it. Answering a wait creates no
// new right.
func (s *server) canWriteTerminal(r *http.Request, card room.Card) bool {
	if !terminalAccess(card).Control {
		return false
	}
	if _, phone := s.phoneViewer(r, false); phone {
		return true
	}
	return s.localViewer(r, false)
}

// handleWaitAnswer types one answer to the prompt the person was shown.
// The screen is read again first; a changed screen types nothing.
func (s *server) handleWaitAnswer(w http.ResponseWriter, r *http.Request, id string, in needAnswerBody) {
	sessionKey, fingerprint, ok := parseWaitID(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no waiting prompt " + id})
		return
	}
	if in.Verdict != ask.VerdictAllow {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "choose one of the answers, or answer at the terminal"})
		return
	}
	card, found := meet.TodayWindow(sessionKey)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "that agent is no longer running; check Team"})
		return
	}
	if !s.canWriteTerminal(r, card) {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "answer it at its terminal on your computer"})
		return
	}
	tail, err := readWaitTail(card.LogPath)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the prompt changed; look at the terminal and answer there"})
		return
	}
	p, showing := agentpty.ParseWait(tail)
	if !showing || p.Fingerprint() != fingerprint {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "the prompt changed; look at the terminal and answer there"})
		return
	}
	keys, err := p.Keys(strings.TrimSpace(in.Option), in.Text)
	if err != nil {
		// Sign-in and permission answers land here: nothing is typed.
		writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}
	if err := waitTypeKeys(card, keys); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "could not type the answer; check the terminal and answer there"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "answered": true})
}
