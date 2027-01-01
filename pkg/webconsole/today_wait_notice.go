// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

// WaitNotice shows one short text on this computer's desktop. The host sets
// it; nil means no notices. It applies the person's own off switch and quiet
// hours. Returning ErrWaitNoticeHeld means the notice is held for quiet hours
// and should be retried on later ticks.
var WaitNotice func(ctx context.Context, text string) error

// ErrWaitNoticeHeld reports that a waiting notice was held during quiet time
// rather than sent.
var ErrWaitNoticeHeld = errors.New("waiting notice held")

const (
	waitNoticeTick = 3 * time.Second
	// An open chat asks every three seconds, so within this time it has shown
	// the question, or a person at the terminal has answered it.
	waitNoticeAfter = 10 * time.Second
	// A person who typed in the terminal this recently is there.
	waitNoticeIdle = 30 * time.Second
	// A told question stays told while one read of the terminals misses it.
	waitNoticeKeep = time.Minute
)

// waitQuestion is one open question of an agent's terminal. A question that
// was handed over and still stands on the screen is one question with two IDs.
type waitQuestion struct {
	ids     []string
	agent   string
	pid     int
	created time.Time
}

// waitNotices remembers which open questions the person has been told about.
type waitNotices struct {
	mu    sync.Mutex
	first map[string]time.Time
	told  map[string]time.Time // when last known open or shown
}

// shown marks questions that a chat in front of the person has drawn.
func (n *waitNotices) shown(ids []string, now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.told == nil {
		n.told = map[string]time.Time{}
	}
	for _, id := range ids {
		n.told[id] = now
	}
}

// due returns the question to announce now, each at most once. The next one
// comes with the next round, when it may have been answered or shown.
func (n *waitNotices) due(open []waitQuestion, now time.Time, typing func(pid int) bool) (waitQuestion, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.told == nil {
		n.told = map[string]time.Time{}
	}
	first := map[string]time.Time{}
	var out waitQuestion
	found := false
	for _, q := range open {
		at, told := now, false
		for _, id := range q.ids {
			if seen, ok := n.first[id]; ok && seen.Before(at) {
				at = seen
			}
			_, ok := n.told[id]
			told = told || ok
		}
		if !found && !told && now.Sub(at) >= waitNoticeAfter && !typing(q.pid) {
			out, found = q, true
		}
		for _, id := range q.ids {
			first[id] = at
			if told {
				n.told[id] = now
			}
		}
	}
	n.first = first
	for id, last := range n.told {
		if now.Sub(last) > waitNoticeKeep {
			delete(n.told, id)
		}
	}
	return out, found
}

// handedQuestions lists, per session, the open requests that carry a question
// of its terminal, oldest first.
func handedQuestions(now time.Time) map[string][]ask.Request {
	handed := map[string][]ask.Request{}
	pending, _ := ask.PendingNeeds()
	for _, p := range pending {
		if from, ok := p.TerminalQuestion(); ok && from != "" && p.Pending(now) {
			handed[from] = append(handed[from], p)
		}
	}
	for _, rs := range handed {
		slices.SortFunc(rs, func(a, b ask.Request) int { return a.Created.Compare(b.Created) })
	}
	return handed
}

// openQuestions lists what the terminals of this computer ask right now. A
// terminal that is just quiet asks nothing.
func (s *server) openQuestions(now time.Time) []waitQuestion {
	seats, err := meet.TodaySeats()
	if err != nil {
		return nil
	}
	cards := map[string]room.Card{}
	names := map[string]string{} // by session ID and nick
	pids := map[string]int{}
	for _, seat := range seats {
		card := seat.Window()
		if !seat.Live || seat.SessionKey == "" || !room.LocalOwner(card) {
			continue
		}
		cards[seat.SessionKey] = card
		for _, id := range []string{card.ID, card.Nick} {
			if id != "" && names[id] == "" {
				names[id], pids[id] = waitAgentName(seat), card.PID
			}
		}
	}
	var out []waitQuestion
	asked := map[string]int{} // per session: its oldest request in out, the one on the screen
	for from, rs := range handedQuestions(now) {
		name := names[from]
		if name == "" {
			name = "An agent"
		}
		asked[from] = len(out)
		for _, r := range rs {
			out = append(out, waitQuestion{ids: []string{r.ID}, agent: name, pid: pids[from], created: r.Created})
		}
	}
	ctx, members := s.bossSnapshot(now)
	work := map[string]team.Member{}
	for _, m := range members {
		if m.WindowKey != "" && m.Working() {
			work[m.WindowKey] = m
		}
	}
	unwatchedNoticed := false
	for _, w := range s.seatWaits(seats, now) {
		card, ok := cards[w.SessionKey]
		if !ok || w.WaitKind == "quiet" || !terminalAccess(card).Control {
			continue
		}
		// Any agent whose boss is an agent (including sprint members even when
		// nobody above runs) does not reach the desktop for ordinary waits.
		if !personOnly(w.WaitKind) {
			m, hasMember := work[w.SessionKey]
			if !hasMember {
				m = memberForCard(card)
			}
			boss := team.BossOf(m, ctx)
			if boss.IsAgent() {
				continue
			}
			if unwatchedNoticed {
				continue
			}
			unwatchedNoticed = true
		}
		if w.WaitKind == string(agentpty.WaitKindPermission) {
			i, handed := asked[card.ID]
			if !handed && card.Nick != "" {
				i, handed = asked[card.Nick]
			}
			if handed {
				out[i].ids = append(out[i].ids, w.ID)
				continue
			}
		}
		out = append(out, waitQuestion{ids: []string{w.ID}, agent: w.WaitAgent, pid: card.PID, created: w.Created})
	}
	slices.SortFunc(out, func(a, b waitQuestion) int { return a.created.Compare(b.created) })
	return out
}

// watchWaits tells the person on the desktop about a question the chat has
// not shown. The text names the agent only.
func (s *server) watchWaits(ctx context.Context, log io.Writer) {
	tick := time.NewTicker(waitNoticeTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		s.noticeWaits(ctx, log, time.Now())
	}
}

func (s *server) noticeWaits(ctx context.Context, log io.Writer, now time.Time) {
	typing := func(pid int) bool { return typedWithin(pid, now, waitNoticeIdle) }
	if q, ok := s.notices.due(s.openQuestions(now), now, typing); ok {
		s.sendWaitNotice(ctx, log, q, now)
	}
}

func (s *server) sendWaitNotice(ctx context.Context, log io.Writer, q waitQuestion, now time.Time) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := WaitNotice(ctx, q.agent+" waits for your answer")
	if errors.Is(err, ErrWaitNoticeHeld) {
		return
	}
	// Mark as told only when sent (or failed once, keeping today's behaviour);
	// held notices stay untold so they are retried until quiet time ends.
	s.notices.shown(q.ids, now)
	if err != nil {
		fmt.Fprintf(log, "The notification for a waiting terminal failed: %v. The question stands in Needs you; bashy notify waiting shows the setting.\n", err)
	}
}
