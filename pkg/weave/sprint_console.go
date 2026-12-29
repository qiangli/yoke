// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package weave

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/spf13/cobra"
)

// consoleHandoff marks a handoff asked for by the owner, signed in at the
// console of this computer. A web server has no terminal, so the usual proof
// of the person cannot be made there; the console's sign-in is the proof. Only
// this package can set the mark: no flag, variable or name reaches it.
type consoleHandoff struct{ owner, repo string }

type consoleHandoffKey struct{}

func consoleCaller(cmd *cobra.Command) (consoleHandoff, bool) {
	c, ok := cmd.Context().Value(consoleHandoffKey{}).(consoleHandoff)
	return c, ok
}

var (
	ErrSprintNoReviewer = errors.New("this sprint has nobody to check the new manager's work; choose a personal assistant first, or set one with bashy sprint handoff --reviewer")
	ErrSprintReviewer   = errors.New("this member checks the sprint's work and cannot also manage it")
	ErrSprintNoFolder   = errors.New("this sprint's folder is missing; check its stories with bashy sprint show")
	// ErrSprintManagerChanged: another handoff or take came first. The member
	// started for this one is stopped again.
	ErrSprintManagerChanged = errors.New("this sprint got another manager in the meantime; nothing was changed")
	// ErrHandoffRecorded: the sprint has its new manager, who was not told.
	ErrHandoffRecorded = errors.New("handoff recorded")

	errRemoteWorkerRetained = errors.New("remote worker retained through sprint end")
)

// sameSprintManager reports whether a sprint is still with the manager it had.
// Two conversations of one member share a name, so the instance counts too.
func sameSprintManager(before, now *weaveStory) bool {
	manager := func(s *weaveStory) [2]string {
		if s.Lease == nil {
			return [2]string{}
		}
		return [2]string{s.Lease.Holder, s.Lease.Instance}
	}
	return before.PoolLease == now.PoolLease && before.LeaseEpoch == now.LeaseEpoch && manager(before) == manager(now)
}

// SprintReviewer is who checks the work of a sprint's next manager: the
// reviewer on its card, else the personal assistant. It returns the seat to
// pass to --reviewer and the member that holds it.
func SprintReviewer(sprint int64) (seat, member string, err error) {
	s, err := sprintOwnerSnapshot(sprint)
	if err != nil {
		return "", "", err
	}
	if seat = strings.TrimSpace(s.Reviewer); seat == "" {
		seat = "assistant"
		if holder, ok := bus.RoleHolderFor(seat); !ok || strings.TrimSpace(holder) == "" {
			return "", "", ErrSprintNoReviewer
		}
	}
	member = sprintReviewerHolder(seat)
	if a, ok := fleetCatalog().Agent(member); ok {
		member = a.Name
	}
	return seat, member, nil
}

// HandoffFromConsole gives a sprint to another member of the team. It is
// `sprint handoff N --to member:NAME`, run for the signed-in owner. The caller
// must have verified that sign-in.
func HandoffFromConsole(ctx context.Context, open func(context.Context) (*agentpool.Pool, error), owner string, sprint int64, member string) error {
	if strings.TrimSpace(owner) == "" {
		return errors.New("sign in on this computer first")
	}
	seat, reviewer, err := SprintReviewer(sprint)
	if err != nil {
		return err
	}
	if strings.EqualFold(reviewer, member) {
		return ErrSprintReviewer
	}
	cards, err := TodaySprints()
	if err != nil {
		return err
	}
	var repo string
	for _, card := range cards {
		if card.Number == sprint {
			repo = card.Root
		}
	}
	if repo == "" {
		return ErrSprintNoFolder
	}
	cmd := NewSprintCmd(WithSprintPool(open))
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	n := strconv.FormatInt(sprint, 10)
	cmd.SetArgs([]string{"handoff", n, "--to", "member:" + member, "--reviewer", seat, "-m",
		"Take sprint " + n + ". The owner made you its manager on the Team page. Read the card with bashy sprint show " + n +
			", then follow bashy conductor --help."})
	if err := cmd.ExecuteContext(context.WithValue(ctx, consoleHandoffKey{}, consoleHandoff{owner: owner, repo: repo})); err != nil {
		return consoleHandoffError(err, strings.TrimSpace(out.String()))
	}
	return nil
}

// consoleHandoffError gives the page back what the command said. A sprint
// command prints its error and returns only an exit code, so the two outcomes
// the page tells apart are found in the text.
func consoleHandoffError(err error, printed string) error {
	for _, known := range []error{ErrSprintManagerChanged, ErrHandoffRecorded} {
		if strings.Contains(printed, known.Error()+" but ") || strings.Contains(printed, known.Error()+"; ") {
			return fmt.Errorf("%w: %s", known, printed)
		}
	}
	return fmt.Errorf("%w: %s", err, printed)
}
