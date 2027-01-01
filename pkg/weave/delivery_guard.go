package weave

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// A single sprint assign synchronously launches and claims the same story.
// Carry the consumed decision only on that call stack, never on disk, in
// launch options or in the worker's environment.
type personalDispatch struct {
	sprint                     int64
	story, actor, role, holder string
}
type personalDispatchKey struct{}

func (d personalDispatch) matches(sprint int64, story, actor string) bool {
	if d.sprint != sprint || d.story != story || d.actor != actor || d.role == "" {
		return false
	}
	role, holder := deliverySeat(actor)
	return d.role == role && d.holder == holder
}

func (d personalDispatch) attach(cmd *cobra.Command) func() {
	old := cmd.Context()
	ctx := old
	if ctx == nil {
		ctx = context.Background()
	}
	cmd.SetContext(context.WithValue(ctx, personalDispatchKey{}, d))
	return func() { cmd.SetContext(old) }
}

func personalDispatchFor(cmd *cobra.Command) personalDispatch {
	if ctx := cmd.Context(); ctx != nil {
		d, _ := ctx.Value(personalDispatchKey{}).(personalDispatch)
		return d
	}
	return personalDispatch{}
}

func deliveryManager(s *weaveStory, target string) bool {
	if s.Lease != nil && s.Lease.Holder != "" {
		return deliveryIdentity(target, s.Lease.Holder, s.Lease.Instance)
	}
	return s.Owner != "" && deliveryIdentity(target, s.Owner, "")
}

// Explicit review permission never grants permission to review one's own
// delivery, accept one's own review, or waive the vendor and band rules.
func checkPersonalReview(s *weaveStory, story, actor, worker string) (string, error) {
	role, holder := deliverySeat(actor)
	if role == "" {
		return actor, nil
	}
	if story == "" || holder == "" || deliveryManager(s, holder) {
		return "", fmt.Errorf("choose an independent reviewer for this story, separate from the sprint manager")
	}
	a, at, am, ae := fleetCatalog().Binding(worker)
	r, rt, rm, re := fleetCatalog().Binding(holder)
	if ae != nil || re != nil || strings.EqualFold(at.Name, rt.Name) {
		return "", fmt.Errorf("choose a fleet reviewer from a different vendor than the author")
	}
	events, err := sprintAssignReadEvents()
	if err != nil {
		return "", err
	}
	pool, _, err := seatPool("", events, time.Now())
	if err != nil {
		return "", err
	}
	band := func(name, key string, seed int) int {
		for _, e := range pool {
			if e.Agent == name {
				return e.Band
			}
		}
		return seatBand(seed, events, key).Band
	}
	if band(r.Name, r.MatrixKey(), rm.Band) < band(a.Name, a.MatrixKey(), am.Band) {
		return "", fmt.Errorf("choose a reviewer at or above the author's band")
	}
	return r.Name, checkDeliveryMandate(s.ID, story, actor, "review")
}

func checkAssignmentOwner(current, selected string) error {
	if current != "" && !strings.EqualFold(current, selected) {
		return fmt.Errorf("story is held by %s; coordinate a handoff or use bashy sprint reassign", current)
	}
	return nil
}
