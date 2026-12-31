package team

import (
	"cmp"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// ManagerStatus describes the current lease only. The saved owner survives a
// handoff, and the board column describes the sprint, not its manager.
func ManagerStatus(column, holder string, live role.Liveness) string {
	switch {
	case column == "done":
		return "ended"
	case holder == "":
		return "unassigned"
	case live == role.LivenessLive:
		return "live"
	case live == role.LivenessLapsed:
		return "stale"
	default:
		return "unknown"
	}
}

// PageCards receives the read-only live inventory. A parent's PID can
// outlive an externally reported child. Never count its expired assignment.
func PageCards(cards []room.Card, now time.Time) []room.Card {
	var out []room.Card
	for _, c := range cards {
		// An instance claim anchors a launch. It is not another session.
		if c.Mode == "shell" || strings.HasPrefix(c.ID, "instance:") {
			continue
		}
		if c.Mode == "external" || c.LeaseUntil != "" {
			until, err := time.Parse(time.RFC3339, c.LeaseUntil)
			if err != nil || !now.Before(until) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

func CardMember(c room.Card) string {
	if c.Mode == "external" {
		return cmp.Or(c.Member, c.Nick, c.ID)
	}
	return cmp.Or(c.Member, c.ID)
}

// StatusCounts counts identities once and keeps the number of addressable
// launches separate. A live lease does not add a process or start a sprint.
type StatusCounts struct {
	Agents   int `json:"agents"`
	Sessions int `json:"sessions"`
	Doing    int `json:"doing"`
	Managers int `json:"managers"`
}

func CountCards(cards []room.Card) StatusCounts {
	var out StatusCounts
	names := map[string]bool{}
	cat := fleet.New()
	for _, c := range cards {
		name := CardMember(c)
		if a, ok := cat.Agent(name); ok {
			name = a.Name
		}
		names[name] = true
		out.Sessions++
	}
	out.Agents = len(names)
	return out
}

func (s *StatusCounts) AddSprint(column, manager string) {
	if column == "doing" {
		s.Doing++
	}
	if manager == "live" {
		s.Managers++
	}
}

// SessionActivity shares the same evidence and wait rules as the Team row.
// The session ID remains the address for commands even for a named child.
func SessionActivity(c room.Card, waits map[string]string, now time.Time) string {
	m := Member{Session: c.ID, Name: CardMember(c), Nick: c.Nick, State: "live"}
	m.applyActivity(c, waits, now)
	return m.Activity
}
