package team

import (
	"fmt"
	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
	"os"
	"slices"
	"time"
)

// The ask package installs this read-only projection to avoid a package cycle.
var PendingActivity func(time.Time) map[string]string

const QuietFor = 10 * time.Minute

func ActivityRank(state string) int {
	return slices.Index([]string{"waiting_owner", "quiet", "working", "waiting_member", "stopped", "idle", "free", "unknown"}, state)
}
func (m Member) Working() bool { return m.State == "leased" || m.State == "live" }
func WindowKey(c room.Card) string {
	return ConversationKey(fmt.Sprintf("session:%s:%d:%s", c.ID, c.PID, c.HolderStart))
}
func (m *Member) applyActivity(c room.Card, waits map[string]string, now time.Time) {
	m.Activity = "free"
	if m.Working() {
		m.Activity = "working"
	}
	if c.ID != "" {
		m.Joined, _ = time.Parse(time.RFC3339, c.Joined)
		if m.Todo == "" || !c.AssignmentStart.IsZero() {
			m.Todo = c.Todo
		}
		m.OneShot = c.Mode == "oneshot"
		m.WindowKey = WindowKey(c)
		if c.Turn.Active(now) {
			m.Turn = c.Turn
			m.Activity = "stopped"
		}
		if m.Starter == "" {
			m.Starter = c.LaunchedBy
		}
		if m.Starter == "" {
			m.Starter = c.Principal
		}
		if m.Since.IsZero() {
			m.Since = m.Joined
		}
		if m.Task == "" || !c.AssignmentStart.IsZero() {
			m.Task = c.Task
		}
		if c.Sprint > 0 && (m.Sprint == 0 || !c.AssignmentStart.IsZero()) {
			m.Sprint = c.Sprint
		}
		if !c.AssignmentStart.IsZero() {
			m.Since = c.AssignmentStart
		}
		if st, err := os.Lstat(c.LogPath); err == nil && st.Mode().IsRegular() && room.LocalOwner(c) {
			last := st.ModTime()
			if st.Size() > 0 {
				m.LastOutput = last
			}
			if m.Since.After(last) {
				last = m.Since
			}
			if m.Activity == "working" && now.Sub(last) >= QuietFor {
				m.Activity = "quiet"
			}
			// A one-shot member's log is JSON event lines, not a terminal
			// screen: help text inside a tool's output can match as a
			// question, so its text is never read as one.
			if m.Working() && m.Activity != "stopped" && !m.OneShot && !room.HasCapability(c, room.CapReplyText) && now.Sub(last) >= 3*time.Second {
				if tail, err := agentpty.ReadWaitTail(c.LogPath); err == nil {
					if _, ok := agentpty.ParseWait(agentpty.WaitScreen(tail, c.Cols, c.Rows)); ok {
						m.Activity = "waiting_owner"
					}
				}
			}
		}
	}
	// A live control channel by itself is presence, not a task.
	if m.Activity == "working" && m.State == "live" && c.ID != "" && c.Mode != "oneshot" && c.Mode != "weave" && c.Mode != "external" && m.Task == "" && m.Todo == "" && c.AssignmentStart.IsZero() && m.LastOutput.IsZero() {
		m.Activity = "idle"
	}
	if c.ID != "" && m.Working() && m.Activity != "stopped" && m.Activity != "waiting_owner" && !m.OneShot {
		if hs, ok := teamrun.LookupHealSession(c.ID, c.PID, c.HolderStart); ok {
			switch {
			case hs.Unknown:
				m.Activity = "unknown"
				m.FreeSince = time.Time{}
			case !hs.FreeSince.IsZero() && m.Task == "" && m.Todo == "":
				m.Activity = "free"
				m.FreeSince = hs.FreeSince
			}
		}
	}
	for _, key := range []string{m.Session, m.Name, m.Nick} {
		if key == "" || !m.Working() {
			continue
		}
		switch waits[key] {
		case "waiting_owner":
			m.Activity = "waiting_owner"
		case "waiting_member":
			if m.Activity == "working" || m.Activity == "idle" {
				m.Activity = "waiting_member"
			}
		}
	}
}

// Work groups the inventory by lasting identity. The most urgent assignment
// supplies the status. Chat follows the most recently joined window that takes
// messages. A stopped window takes none now, and a one-shot, such as the turn that
// answers the person right now, never does; they are chosen only without a better one.
type Work struct {
	Member
	Sessions   []string
	Newest     Member
	Leased     bool
	StopSprint int64
}

func chatRank(m Member) int {
	switch {
	case m.OneShot:
		return 2
	case m.Turn != nil: // set only while it is stopped, also when a question waits
		return 1
	}
	return 0
}

func GroupWork(rows []Member) []Work {
	var out []Work
	index := map[string]int{}
	for _, m := range rows {
		i, ok := index[m.Name]
		if !ok {
			i = len(out)
			index[m.Name] = i
			out = append(out, Work{Member: m})
		}
		w := &out[i]
		if ActivityRank(m.Activity) < ActivityRank(w.Activity) || m.Activity == w.Activity && m.Joined.After(w.Joined) {
			w.Member = m
		}
		if m.State == "leased" {
			w.Leased = true
			w.StopSprint = m.LeaseSprint
		}
		if m.Session != "" && (m.Working() || m.WindowKey != "") {
			w.Sessions = append(w.Sessions, m.Session)
			better := chatRank(m) - chatRank(w.Newest)
			if w.Newest.Session == "" || better < 0 || better == 0 && m.Joined.After(w.Newest.Joined) {
				w.Newest = m
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Work) int { return ActivityRank(a.Activity) - ActivityRank(b.Activity) })
	return out
}
