package meet

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// Group by the live terminal, not a role's name or the order of board rows.
// Whatever seat the chooser encounters first must have the full context.
type windowActivity struct {
	seats   []*TodaySeat
	held    map[int64]string
	writers map[string]time.Time
	joined  time.Time
}

func setWindowContexts(seats []TodaySeat, sprints []role.SprintSeat, shells []room.Card, now time.Time) {
	windows := map[string]*windowActivity{}
	byPID := map[int]*windowActivity{}
	for i := range seats {
		s := &seats[i]
		if s.SessionKey == "" {
			continue
		}
		c := s.card
		w := windows[s.SessionKey]
		if w == nil {
			joined, _ := time.Parse(time.RFC3339, c.Joined)
			w = &windowActivity{held: map[int64]string{}, writers: map[string]time.Time{c.ID: joined}, joined: joined}
			if s.instance != "" {
				w.writers[s.instance] = joined
			}
			windows[s.SessionKey] = w
			if _, ambiguous := byPID[c.PID]; ambiguous {
				byPID[c.PID] = nil
			} else {
				byPID[c.PID] = w
			}
		}
		w.seats = append(w.seats, s)
		if s.sprint != 0 {
			w.held[s.sprint] = s.Task
		}
	}

	if len(windows) == 0 {
		return
	}
	// Presence cards identify the harness under a terminal. They can explain
	// a thread entry but never establish a seat, delivery target or reply proof.
	for _, shell := range shells {
		joined, err := time.Parse(time.RFC3339, shell.Joined)
		if err != nil || shell.ID != fmt.Sprintf("shell:%s:%d", shell.Tool, shell.PID) {
			continue
		}
		w := parentWindow(shell.PID, byPID)
		if w == nil || joined.Before(w.joined) {
			continue
		}
		w.writers[shell.ID] = joined
	}
	for _, w := range windows {
		context := w.context(sprints, now)
		for _, s := range w.seats {
			s.Context = context
		}
	}
}

// Stop at the nearest terminal, including an ambiguous one, so nested
// sessions never credit a contribution to an outer window.
func parentWindow(pid int, byPID map[int]*windowActivity) *windowActivity {
	for depth := 0; depth < 128; depth++ {
		parent, ok := bus.ParentProcess(pid)
		if !ok || parent <= 1 || parent == pid {
			return nil
		}
		if w, found := byPID[parent]; found {
			return w
		}
		pid = parent
	}
	return nil
}

func (w *windowActivity) context(board []role.SprintSeat, now time.Time) string {
	var context string
	if len(w.held) > 0 {
		var held []role.SprintSeat
		for _, sprint := range board {
			if _, ok := w.held[sprint.Number]; !ok {
				continue
			}
			if sprint.Activity.IsZero() {
				for _, at := range sprint.LastWrite {
					if at.After(sprint.Activity) {
						sprint.Activity = at
					}
				}
			}
			held = append(held, sprint)
		}
		if len(held) == 1 {
			context = sprintContext(held[0].Number, w.held[held[0].Number])
		} else if len(held) > 1 {
			slices.SortFunc(held, func(a, b role.SprintSeat) int {
				if order := b.Activity.Compare(a.Activity); order != 0 {
					return order
				}
				return cmp.Compare(b.Number, a.Number)
			})
			numbers := make([]string, len(held))
			for i, s := range held {
				numbers[i] = strconv.FormatInt(s.Number, 10)
			}
			context = "Sprints " + strings.Join(numbers, ", ")
		}
	} else {
		var latest time.Time
		for _, sprint := range board {
			for id, since := range w.writers {
				if at := sprint.LastWrite[id]; at.After(latest) && !at.Before(since) {
					latest = at
					context = sprintContext(sprint.Number, sprint.Title)
				}
			}
		}
		if cwd := w.seats[0].card.Cwd; context == "" && cwd != "" {
			context = filepath.Base(cwd)
		}
	}
	if w.joined.IsZero() {
		return context
	}
	if context != "" {
		context += " · "
	}
	return context + windowStart(w.joined, now)
}

func sprintContext(number int64, title string) string {
	text := fmt.Sprintf("Sprint %d", number)
	if title != "" {
		text += " · " + title
	}
	return text
}

func windowStart(joined, now time.Time) string {
	joined = joined.In(now.Location())
	switch joined.Format(time.DateOnly) {
	case now.Format(time.DateOnly):
		return joined.Format("started 15:04")
	case now.AddDate(0, 0, -1).Format(time.DateOnly):
		return joined.Format("started yesterday 15:04")
	default:
		return joined.Format("started 2006-01-02 15:04")
	}
}
