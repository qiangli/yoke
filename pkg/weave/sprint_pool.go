package weave

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/spf13/cobra"
)

type sprintPoolKey struct{}
type poolOpener func(context.Context) (*agentpool.Pool, error)

// WithSprintPool keeps the host observation and PTY backend outside weave.
func WithSprintPool(open poolOpener) SprintOption {
	return func(cmd *cobra.Command) {
		// ExecuteContext replaces the root context. Install the opener on
		// each invocation so embedded and standalone commands behave alike.
		for _, child := range cmd.Commands() {
			if run := child.RunE; run != nil {
				child.RunE = func(c *cobra.Command, args []string) error {
					c.SetContext(context.WithValue(c.Context(), sprintPoolKey{}, open))
					return run(c, args)
				}
			}
		}
	}
}
func openSprintPool(cmd *cobra.Command) (*agentpool.Pool, error) {
	open, _ := cmd.Context().Value(sprintPoolKey{}).(poolOpener)
	if open == nil {
		return nil, fmt.Errorf("dispatcher unavailable; use bashy fleet pool status")
	}
	return open(cmd.Context())
}

// proveSprintCaller is a seam for tests.
var proveSprintCaller = bus.ProveCaller

// sprintCallerHolds reports whether the proven caller is the sprint's manager.
func sprintCallerHolds(s *weaveStory, c bus.ProvenCaller) bool {
	if s.Lease == nil {
		return false
	}
	if sprintLeaseTokenPresented(s) {
		return true
	}
	return slices.ContainsFunc(append([]string{c.Session}, c.Names...), func(n string) bool {
		if n == "" {
			return false
		}
		id, ok := bus.ExplicitInstanceID(n)
		return strings.EqualFold(n, s.Lease.Holder) || ok && strings.EqualFold(id, s.Lease.Instance)
	})
}

func leaseSprintSeat(cmd *cobra.Command, s *weaveStory, to, vendor, reviewer string) (agentpool.Session, error) {
	id := s.ID
	var member string
	var band int
	var err error
	if name, ok := strings.CutPrefix(to, "member:"); ok {
		if member = strings.TrimSpace(name); member == "" {
			return agentpool.Session{}, fmt.Errorf("--to member: needs a name; choose one with bashy agent roster")
		}
	} else if band, err = sprintPoolBand(to); err != nil {
		return agentpool.Session{}, err
	}
	repo, err := os.Getwd()
	if err != nil {
		return agentpool.Session{}, err
	}
	p, err := openSprintPool(cmd)
	if err != nil {
		return agentpool.Session{}, err
	}
	var allowed map[string]bool
	if member != "" {
		a, err := p.ResolveMember(member)
		if err != nil {
			return agentpool.Session{}, err
		}
		if fleet.SameMember(a.Name, reviewMember(reviewer)) {
			return agentpool.Session{}, ErrSprintReviewer
		}
		if err := checkDeliveryMandate(id, "", a.Name, "manage"); err != nil {
			if _, ok := consoleCaller(cmd); ok {
				return agentpool.Session{}, ErrCoordinatorManager
			}
			return agentpool.Session{}, err
		}
	} else {
		allowed = map[string]bool{}
		judge := reviewMember(reviewer)
		for _, a := range p.Agents {
			if role, _ := deliverySeat(a.Name); role == "" && !fleet.SameMember(a.Name, judge) {
				allowed[a.Name] = true
			}
		}
		if len(allowed) == 0 && len(p.Agents) > 0 {
			return agentpool.Session{}, fmt.Errorf("no independent manager is available. Enable another member or report the blocker")
		}
	}
	if console, ok := consoleCaller(cmd); ok {
		return p.LeaseManagerForOwner(cmd.Context(), agentpool.Request{Sprint: id, Role: "manager", Repo: console.repo, Member: member})
	}
	caller, callerErr := proveSprintCaller()
	if !sprintCallerHolds(s, caller) {
		if err := p.MayAppoint(caller, callerErr); err != nil {
			return agentpool.Session{}, err
		}
	}
	seat, err := p.Lease(agentpool.WithYoloFlag(cmd), agentpool.Request{Sprint: id, Role: "manager", Vendor: vendor, Repo: repo, Band: band, Member: member, AllowedBindings: allowed})
	if !errors.Is(err, agentpool.ErrNoBindings) {
		return seat, err
	}
	// The pool is opt-in. Ask once across retries without enabling anything.
	name := "AGENT"
	var candidates []dispatch.Agent
	for _, a := range p.Agents {
		if allowed == nil || allowed[a.Name] {
			candidates = append(candidates, a)
		}
	}
	if picks := dispatch.Match(time.Now(), []dispatch.Item{{Band: band, Repo: repo}}, candidates, p.Limits); len(picks) > 0 {
		name = picks[0].Agent.Name
	}
	r, raiseErr := ask.RaiseNeed(ask.NeedSpec{
		Kind: ask.NeedDecision, At: "owner", Key: "fleet-pool-bind", Sprint: strconv.FormatInt(id, 10),
		Title:     "The manager pool is idle. Enable a binding with bashy fleet pool bind " + name + "?",
		Options:   []ask.ApprovalOption{{ID: "bind", Name: "Enable binding"}, {ID: "wait", Name: "Keep idle"}},
		Recommend: "bind", Default: "wait", Risk: []string{"money"},
	})
	if raiseErr != nil {
		return seat, errors.Join(err, raiseErr)
	}
	return seat, fmt.Errorf("%w; see bashy approve show %s", err, r.ID)
}
func releaseSprintSeat(cmd *cobra.Command, lease string) error {
	if strings.HasPrefix(lease, "circle:") {
		return finishCircle(cmd, lease, false)
	}
	if lease == "" {
		return nil
	}
	p, err := openSprintPool(cmd)
	if err != nil {
		return err
	}
	if err := p.Release(context.WithoutCancel(cmd.Context()), lease); err != nil {
		return fmt.Errorf("recycling sprint seat: %w; check bashy fleet pool status", err)
	}
	return nil
}

// sprintPoolTarget reports a handoff target the local pool must lease.
func sprintPoolTarget(to string) bool {
	return strings.HasPrefix(to, "band:") || strings.HasPrefix(to, "member:")
}

func sprintPoolBand(to string) (int, error) {
	band := strings.ToUpper(strings.TrimPrefix(to, "band:"))
	if len(band) != 2 || band[0] != 'L' || band[1] < '1' || band[1] > '5' {
		return 0, fmt.Errorf("invalid band %q; use --to band:L4", to)
	}
	return int(band[1] - '0'), nil
}
