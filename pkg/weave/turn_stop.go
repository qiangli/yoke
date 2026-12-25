package weave

import (
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/room"
)

func init() {
	chat.ResolveTurnBrief = func(c room.Card) chat.TurnBrief {
		var b chat.TurnBrief
		if dir, err := sprintStoreDir(); err == nil {
			if q, err := readWeaveQueue(dir); err == nil && q != nil {
				claims, _ := coord.List(coord.DefaultDir())
				b = turnBrief(q.Stories, c, claims...)
			}
		}
		if b.Supervisor == "" {
			if pdir, err := agentpool.DefaultDir(); err == nil {
				if _, sessions, err := (&agentpool.Pool{Dir: pdir}).Inventory(); err == nil {
					if pb := poolTurnBrief(sessions, c); pb.Supervisor != "" {
						b.Supervisor = pb.Supervisor
						if b.Sprint == 0 {
							b.Sprint = pb.Sprint
						}
					}
				}
			}
		}
		return b
	}
}

func poolTurnBrief(sessions []agentpool.Session, c room.Card) chat.TurnBrief {
	for _, x := range sessions {
		if x.Lease == "" || x.Holder == "" {
			continue
		}
		if x.ID == c.ID || (c.Member != "" && x.Agent.Name == c.Member) {
			b := chat.TurnBrief{Supervisor: x.Holder}
			if x.Request != nil {
				b.Sprint = x.Request.Sprint
			}
			return b
		}
	}
	return chat.TurnBrief{}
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
