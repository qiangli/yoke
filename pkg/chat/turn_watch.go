package chat

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
)

// TurnBrief is resolved when a turn stops. A lease may change after launch.
type TurnBrief struct {
	Sprint            int64
	Story, Supervisor string
}

var ResolveTurnBrief = func(room.Card) TurnBrief { return TurnBrief{} }

type turnWatch struct {
	card    room.Card
	starter string
	vendorLog
	home             string
	offsets          map[string]int64
	mu               sync.Mutex
	tail             string
	lastWrite        time.Time
	pending, current *room.TurnStop
	due              time.Time
	notified         bool
}

func newTurnWatch(c room.Card) *turnWatch {
	home, _ := os.UserHomeDir()
	w := &turnWatch{card: c, starter: principalName(), home: home, offsets: map[string]int64{},
		vendorLog: vendorLog{tool: c.Tool, cwd: c.Cwd, start: time.Now().UTC().Truncate(time.Millisecond)}}
	if w.cwd == "" {
		w.cwd, _ = os.Getwd()
	}
	if w.tool == "zcode" {
		for _, p := range w.paths() {
			if st, err := os.Stat(p); err == nil {
				w.offsets[p] = st.Size()
			}
		}
	}
	return w
}
func (w *turnWatch) paths() []string {
	if w.home == "" {
		return nil
	}
	var pattern string
	switch w.tool {
	case "zcode":
		pattern = ".zcode/cli/log/zcode-*.jsonl"
	case "muse":
		pattern = ".local/share/muse/sessions/*/*/*/*/session.jsonl"
	default:
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(w.home, pattern))
	return paths
}

// Keep a small screen fallback, never put screen or log contents in a notice.
func (w *turnWatch) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastWrite = time.Now()
	w.tail += string(p[max(0, len(p)-readyTailBytes):])
	w.tail = w.tail[max(0, len(w.tail)-readyTailBytes):]
	if i := strings.LastIndex(w.tail, "\x1b[2J"); i >= 0 {
		w.tail = w.tail[i+4:]
	}
	return len(p), nil
}
func (w *turnWatch) screen(now time.Time) turnEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.tail == "" || now.Sub(w.lastWrite) < 6*time.Second {
		return turnEvent{}
	}
	rows := strings.Split(strings.TrimSpace(w.tail), "\n")
	w.tail = ""
	// Require a standalone vendor error panel and its retry control. Prose,
	// transcript quotations, command output and partial redraws do not count.
	if len(rows) != 2 {
		return turnEvent{}
	}
	msg, control := agentpty.ScreenText(rows[0]), agentpty.ScreenText(rows[1])
	if control != "Press Enter to retry" {
		return turnEvent{}
	}
	switch msg {
	case "✖ Turn failed", "✖ API Error: Service unavailable", "✖ Request failed":
		return turnEvent{stop: &room.TurnStop{State: "error", Since: w.lastWrite.UTC(), Reason: msg}}
	}
	return turnEvent{}
}

func (w *turnWatch) read(path string, now time.Time) {
	dir := filepath.Base(filepath.Dir(path))

	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.ModTime().Before(w.start) {
		return
	}
	off := w.offsets[path]
	if off == st.Size() {
		return
	}
	if w.tool == "zcode" {
		id := zcodePresence(w.home, w.pid)
		if id == "" {
			return
		} // retry a registration in progress on the next poll
		if w.session != "" && w.session != id {
			w.conversationChanged()
		}
		w.session = id
	}
	if off > st.Size() {
		off = 0
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err = f.Seek(off, 0); err != nil {
		return
	}
	reader := bufio.NewReaderSize(io.LimitReader(f, st.Size()-off), 64<<10)
	// Consume complete rows only. Skip oversized output records in bounded space.
	var skipped int
	for {
		line, err := reader.ReadSlice('\n')
		if err == bufio.ErrBufferFull {
			skipped += len(line)
			continue
		}
		if err != nil {
			return
		}
		off += int64(skipped + len(line))
		w.offsets[path] = off
		if skipped != 0 {
			skipped = 0
			continue
		}
		var e turnEvent
		if w.tool == "muse" {
			previous := w.session
			e = w.muse(line, dir)
			if previous != "" && previous != w.session {
				w.conversationChanged()
			}
		} else {
			e = w.zcode(line)
		}
		if e.success || e.stop != nil {
			w.mu.Lock()
			w.tail = ""
			w.mu.Unlock()
			w.observe(e, now)
		}
	}
}

// A terminal failure belongs to the old conversation. A plan limit,
// including one with an inferred time, still applies to the next one.
func (w *turnWatch) conversationChanged() {
	if w.pending != nil && w.pending.State != "limit" {
		w.pending = nil
	}
	if w.current != nil && w.current.State != "limit" {
		w.current = nil
		w.notified = false
	}
	w.mu.Lock()
	w.tail = ""
	w.mu.Unlock()
}

func (w *turnWatch) observe(e turnEvent, now time.Time) {
	if e.success {
		w.pending = nil
		if w.current != nil {
			w.current = nil
			w.notified = false
		}
		return
	}
	if e.stop == nil {
		return
	}
	if s := w.current; s != nil {
		if s.State == "terminal" || s.Blocks(e.stop.Since) && e.stop.State != "terminal" {
			return
		}
		if s.State == e.stop.State && (s.State != "limit" || !e.stop.Since.After(s.Since)) {
			return
		}
	}
	if w.pending != nil && w.pending.State == e.stop.State {
		return
	}
	w.pending = e.stop
	w.due = now.Add(8 * time.Second)
}
func (w *turnWatch) poll(now time.Time) {
	for _, path := range w.paths() {
		w.read(path, now)
	}
	if w.pending == nil {
		w.observe(w.screen(now), now)
	}
	if w.pending != nil && !now.Before(w.due) {
		w.current, w.pending, w.notified = w.pending, nil, false
	}
	if !w.current.Active(now) {
		w.current = nil
	}
	if w.card.Turn != w.current {
		if room.SetTurn(w.card, w.current) == nil {
			w.card.Turn = w.current
		}
	}
	if w.current != nil && !w.notified {
		w.notified = w.notify() == nil
	}
}
func (w *turnWatch) notify() error {
	s, c := w.current, w.card
	brief := ResolveTurnBrief(c)
	to := brief.Supervisor
	if to == "" || to == c.ID {
		to = w.starter
	}
	scope := c.ID + " (" + c.Tool + ")"
	if brief.Sprint > 0 {
		scope += fmt.Sprintf(" sprint %d", brief.Sprint)
	}
	if brief.Story != "" {
		scope += " story " + brief.Story
	}
	action := "retry with bashy chat steer " + c.ID + " <message>"
	switch s.State {
	case "terminal":
		action = "start a fresh session"
		if brief.Sprint > 0 {
			action += fmt.Sprintf(" and run bashy sprint take %d --owner <new-agent>", brief.Sprint)
		}
	case "limit":
		until := s.Reset
		if until.IsZero() {
			until = s.WindowEnd
		}
		if !until.IsZero() {
			action = "wait until " + until.UTC().Format(time.RFC3339) + " then " + action
		}
	}
	body := scope + " " + s.String() + " since " + s.Since.Format(time.RFC3339) + ". " + action
	key := fmt.Sprintf("turn/%s/%s/%d", c.ID, c.Joined, s.Since.UnixNano())
	if _, err := bus.PostMessageOnce(context.Background(), key, bus.Post{From: c.ID, To: to, Body: body}); err != nil {
		return err
	}
	// Interactive sessions can listen under a personal instance inbox.
	if target, ok, _ := room.Find(to); ok && target.ID == to {
		if id, ok := bus.ExplicitInstanceID(target.Principal); ok {
			addr := "instance/" + id
			if sub, err := bus.LoadSubscription(addr); err == nil && sub.Instance == target.ID {
				to = addr
			}
		}
	}
	return room.Notify(room.Event{Actor: c.ID, Principal: c.ID, Target: c.ID, To: to, Body: body})
}

// The PTY owns this goroutine. Join it before removing the session card.
func (w *turnWatch) run(pid int) func() {
	w.pid = pid
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(4 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-tick.C:
				w.poll(now)
			}
		}
	}()
	return func() { close(done); <-finished }
}
