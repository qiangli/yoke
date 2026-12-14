package weave

import (
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/chat"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/spf13/cobra"
)

func deliverSprintHandoff(cmd *cobra.Command, id int64, from, to, brief string) error {
	body := fmt.Sprintf("sprint #%d handoff: %s", id, brief)
	var status string
	if c, ok, err := room.Find(to); err != nil {
		return err
	} else if ok && (c.ID == to || c.Nick == to) && chat.SteerableCard(c) {
		rec, err := chat.Steer(c.ID, from, body)
		if err != nil {
			return fmt.Errorf("handoff recorded but steer failed: %w", err)
		}
		status = rec.TurnStatus()
	} else {
		if _, err := bus.Send(bus.SendRequest{From: from, To: to, Topic: sprintTopic(id), Body: body}); err != nil {
			return fmt.Errorf("handoff recorded but delivery failed: %w", err)
		}
		status = "sent by mb; pending: check with bashy chat sessions"
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "handoff to %s: %s\n", to, status)
	return nil
}

func sprintReviewerHolder(seat string) string {
	if holder, ok := bus.RoleHolderFor(seat); ok {
		return holder
	}
	return seat
}

// The launcher can name the conversation instead of the seat it took.
// Use the holder only for the same instance and owning session recorded by
// take. An unrelated caller must never inherit the sprint owner's identity.
func sprintReviewActor(s *weaveStory) (string, bool) {
	if lease := s.Lease; s.Reviewer != "" && lease != nil && lease.Instance != "" {
		instance, session := sprintLeaseIdentity()
		if strings.EqualFold(instance, lease.Instance) && session == lease.Session {
			return lease.Holder, true
		}
	}
	return weaveConductorIdentity("")
}

func requireSprintReviewer(s *weaveStory, worker string) error {
	actor, known := sprintReviewActor(s)
	if s.Reviewer == "" {
		// Check the supervising seat even after take made its holder the
		// owner. Passing that name as the stalled owner would hide the seat.
		if known {
			seat, held := sprintSupervisorAddress(s.ID, s.Epic, "")
			if held && (strings.EqualFold(actor, seat) || strings.EqualFold(actor, sprintReviewerHolder(seat))) {
				return fmt.Errorf("supervisor %s is not the reviewer for sprint #%d; designate the reviewer with sprint handoff --reviewer before acceptance or end", actor, s.ID)
			}
		}
		return nil
	}
	reviewer := sprintReviewerHolder(s.Reviewer)
	if strings.EqualFold(worker, reviewer) {
		return fmt.Errorf("reviewer %s cannot accept their own story; reassign the work to a distinct worker before review", reviewer)
	}
	if !known || !strings.EqualFold(actor, reviewer) || s.Lease == nil || !strings.EqualFold(s.Lease.Holder, actor) {
		holder := "unclaimed"
		if s.Lease != nil {
			holder = s.Lease.Holder
		}
		if !known {
			actor = "unknown"
		}
		fix := fmt.Sprintf("run bashy sprint take %d --owner %s in the reviewer's session", s.ID, reviewer)
		if s.Lease != nil && !strings.EqualFold(holder, reviewer) {
			fix = fmt.Sprintf("have %s run bashy sprint handoff %d --to %s -m 'review delivery', then %s", holder, s.ID, s.Reviewer, fix)
		}
		return fmt.Errorf("independent review required by %s. Found actor %s and lease holder %s. To review, %s", reviewer, actor, holder, fix)
	}
	return nil
}

func wakeSprintReviewer(cmd *cobra.Command, id int64, from, to, body string) {
	if to == "" {
		return
	}
	if err := bus.SendReview(from, to, sprintTopic(id), body); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "sprint #%d: reviewer %s NOT notified (%v); retry with bashy mb send %s\n", id, to, err, to)
	}
}
