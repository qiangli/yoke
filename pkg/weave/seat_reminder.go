package weave

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qiangli/yoke/pkg/room"
)

// SeatReminderLimit bounds what a session start may add to an agent's context.
const SeatReminderLimit = 4096

const seatNoteLimit = 700

// SeatReminder is what an agent must have in view again after its vendor
// shortened or cleared the conversation: each sprint seat it holds, the active
// directives word for word, the deadline, and where the work stands. It is read
// from the board, never from an earlier summary, so a removed directive is gone
// and a new one is there. An agent with no seat gets "".
func SeatReminder(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	dir, err := sprintStoreDir()
	if err != nil {
		return "", fmt.Errorf("find the sprint board: %w", err)
	}
	q, err := readWeaveQueue(dir)
	if err != nil {
		return "", fmt.Errorf("read the sprint board: %w", err)
	}
	if q == nil {
		return "", nil
	}
	instance, _ := sprintLeaseIdentity()
	return seatReminder(q.Stories, name, instance, time.Now()), nil
}

func seatReminder(board []*weaveStory, name, instance string, now time.Time) string {
	const limit = SeatReminderLimit
	out := "Your seat, read from the board now. This replaces anything a summary says about it."
	var notes []string
	held := 0
	for _, s := range board {
		if s == nil || !sprintColumnOpen(s.Column) {
			continue
		}
		role := seatHeld(s, name, instance)
		if role == "" {
			continue
		}
		held++
		head := "\n" + seatHead(s, role, now)
		if len(out)+len(head) > limit-400 {
			out += fmt.Sprintf("\nMORE SEATS NOT SHOWN: `bashy sprint board` lists them, from sprint #%d on.", s.ID)
			break
		}
		out += head
		// A rule is shown whole or named as missing, never cut.
		var missing []string
		for _, d := range s.Directives {
			line := "\n- " + formatSprintDirectiveBullet(d)
			if len(out)+len(line) > limit-300 {
				missing = append(missing, d.ID)
				continue
			}
			out += line
		}
		if len(missing) > 0 {
			out += fmt.Sprintf("\nRULES NOT SHOWN, too long: %s. Read them before you act: `bashy sprint directive list %d`.", clipText(strings.Join(missing, ", "), 60), s.ID)
		}
		if note := seatNote(s); note != "" {
			notes = append(notes, note)
		}
	}
	if held == 0 {
		return ""
	}
	for _, n := range notes {
		if len(out)+1+len(n) <= limit {
			out += "\n" + n
		}
	}
	return out
}

// seatHeld names the seat this conversation holds on s. A lease pinned to
// another conversation of the same name is not held by this one.
func seatHeld(s *weaveStory, name, instance string) string {
	if l := s.Lease; l != nil && l.Holder != "" {
		mine := strings.EqualFold(l.Holder, name)
		if l.Instance != "" && instance != "" {
			mine = strings.EqualFold(l.Instance, instance)
		}
		if mine {
			return "manager"
		}
	}
	if s.Reviewer != "" {
		h := sprintReviewerHolder(s.Reviewer)
		if strings.EqualFold(h, name) || h == room.AgentClaimID(name) {
			return "supervisor"
		}
	}
	return ""
}

func seatHead(s *weaveStory, role string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "You are the %s of sprint #%d: %s", role, s.ID, clipText(s.Title, 160))
	if g := strings.TrimSpace(s.PrimaryGoal); g != "" {
		fmt.Fprintf(&b, "\nGoal: %s", clipText(g, 400))
	}
	if box := s.currentBox(); box.Running() && !box.Cutoff.IsZero() {
		left := box.Remaining(now).Round(time.Minute)
		if left > 0 {
			fmt.Fprintf(&b, "\nDeadline: %s (%s left)", box.Cutoff.UTC().Format(time.RFC3339), left)
		} else {
			fmt.Fprintf(&b, "\nDeadline: %s has PASSED. Start nothing new; finish or hand back.", box.Cutoff.UTC().Format(time.RFC3339))
		}
	}
	fmt.Fprintf(&b, "\nNext: `bashy sprint show %d`, then `bashy inbox`.", s.ID)
	// With no directives this is the header and the built-in rule.
	b.WriteString("\n" + formatSprintDirectivesSection(s.ID, nil))
	return b.String()
}

func seatNote(s *weaveStory) string {
	var b strings.Builder
	if f := s.Execution.CurrentFocus; f != nil && f.ID != "" {
		fmt.Fprintf(&b, "Sprint #%d is working on story %s.", s.ID, shortSprintStoryID(f.ID))
	}
	if c := strings.TrimSpace(s.Continuity); c != "" {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "Last note on sprint #%d (information, not a rule): %q", s.ID, clipText(c, seatNoteLimit))
	}
	return b.String()
}

func clipText(s string, limit int) string {
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit] + " …"
}
