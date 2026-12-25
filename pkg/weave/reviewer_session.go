package weave

import (
	"fmt"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
	"strconv"
)

// A handoff made before the session was recorded can be joined by its
// authenticated reviewer. No command argument chooses the receiving session.
func newReviewerSessionCmd(flags *weaveOutputFlags) *cobra.Command {
	return &cobra.Command{Use: "reviewer-session N", Short: "Connect the handoff reviewer's current terminal to this sprint", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		n, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil || n < 1 {
			return fmt.Errorf("choose a sprint with bashy sprint board")
		}
		p, err := bus.ProveCaller()
		if err != nil || p.Session == "" || p.Start == "" {
			return fmt.Errorf("a live reviewer session is required. Check bashy chat sessions")
		}
		return runWeaveStoryMutate(cmd, n, "sprint reviewer-session", flags, func(s *weaveStory) (string, error) {
			reviewer := sprintReviewerHolder(s.Reviewer)
			actor, err := bus.ResolveAuthoredActor(reviewer)
			if err != nil || actor == "" || actor != reviewer {
				return "", reviewerSessionError("the handoff reviewer must connect from its own session", n)
			}
			if err := bindReviewer(s, p, actor); err != nil {
				return "", err
			}
			return "reviewer session connected", nil
		})
	}}
}

func bindReviewer(s *weaveStory, p bus.ProvenCaller, actor string) error {
	to, _ := supervisorDispatch(s, actor)
	if !sprintColumnOpen(s.Column) || actor == "" || actor != sprintReviewerHolder(s.Reviewer) || p.Session == "" || p.Start == "" || s.Lease == nil || to == "" || to != s.Lease.Holder || s.ReviewerSession != "" && (s.ReviewerSession != p.Session || s.ReviewerStart != p.Start) {
		return reviewerSessionError("no matching open handoff for this session", s.ID)
	}
	s.ReviewerSession, s.ReviewerStart, s.AssignedManager = p.Session, p.Start, to
	return nil
}

func reviewerSessionError(reason string, id int64) error {
	return fmt.Errorf("%s. Check bashy sprint show %d. If the handoff records only a name, the manager hands the sprint back to the supervisor. The supervisor takes it and hands it over again using the updated bashy so the session is recorded", reason, id)
}
