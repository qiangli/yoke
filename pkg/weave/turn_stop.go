package weave

import (
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/room"
)

func init() {
	chat.ResolveTurnBrief = func(c room.Card) chat.TurnBrief {
		dir, err := sprintStoreDir()
		if err != nil {
			return chat.TurnBrief{}
		}
		q, err := readWeaveQueue(dir)
		if err != nil || q == nil {
			return chat.TurnBrief{}
		}
		claims, _ := coord.List(coord.DefaultDir())
		return turnBrief(q.Stories, c, claims...)
	}
}

func holdsSprint(s *weaveStory, c room.Card) bool {
	if s.Lease == nil {
		return false
	}
	if s.Lease.Instance != "" && strings.HasPrefix(c.Principal, "dhnt:agent/") {
		return c.Principal == "dhnt:agent/"+s.Lease.Instance
	}
	return s.Lease.Holder != "" && room.AgentClaimID(s.Lease.Holder) == c.ID
}

func turnBrief(board []*weaveStory, c room.Card, claims ...*coord.Claim) chat.TurnBrief {
	var fallback chat.TurnBrief
	for _, s := range board {
		if !sprintColumnOpen(s.Column) || s.Lease == nil {
			continue
		}
		b := chat.TurnBrief{Sprint: s.ID}
		prefix := strconv.FormatInt(s.ID, 10) + "/"
		for _, claim := range claims {
			if claim.Kind == storyKind && room.AgentClaimID(claim.Holder.Name) == c.ID && strings.HasPrefix(claim.Resource, prefix) {
				b.Story = strings.TrimPrefix(claim.Resource, prefix)
				break
			}
		}
		if holdsSprint(s, c) {
			if s.Reviewer != "" {
				b.Supervisor = sprintReviewerHolder(s.Reviewer)
			}
		} else if b.Story != "" || s.Reviewer != "" && sprintReviewerHolder(s.Reviewer) == c.ID {
			b.Supervisor = s.Lease.Holder
		} else {
			continue
		}
		if b.Story != "" {
			return b
		}
		if focus := s.Execution.CurrentFocus; focus != nil {
			b.Story = focus.ID
		}
		fallback = b
	}
	return fallback
}

func sprintTurn(s *weaveStory, now time.Time) *room.TurnStop {
	cards, _ := room.PeekMembers()
	for _, c := range cards {
		if c.Turn.Active(now) && holdsSprint(s, c) {
			return c.Turn
		}
	}
	return nil
}
