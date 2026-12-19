package agentpool

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/dispatch"
	"golang.org/x/term"
)

var ErrSupervised = errors.New("item already has a supervisor")
var ErrNoBindings = errors.New("pool has no bindings; choose an agent with bashy agent list and run bashy fleet pool bind AGENT")

// Sessions reads the inventory without warming any agents.
func (p *Pool) Sessions() ([]Session, error) {
	s, err := p.load()
	return s.Sessions, err
}

type Request struct {
	Item      string `json:"item,omitempty"`
	Branch    string `json:"-"`
	Brief     string `json:"-"` // one-shot input, never written to inventory
	Binding   string `json:"binding,omitempty"`
	Workspace string `json:"workspace,omitempty"`
	Band      int    `json:"band"`
	Vendor    string `json:"vendor,omitempty"`
	Repo      string `json:"repo"`
	Role      string `json:"role"`
	Sprint    int64  `json:"sprint,omitempty"`

	// Triage prefers a tool outside the reporting set, subject to capacity.
	AvoidTools []string `json:"-"`
}

var stdinIsTerminal = func() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func unattendedCaller() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BASHY_UNATTENDED_AGENT"))) {
	case "", "0", "false", "off", "no":
	default:
		return true
	}
	return (strings.TrimSpace(os.Getenv("WEAVE_ISSUE")) != "" && strings.TrimSpace(os.Getenv("WEAVE_AGENT")) != "") || !stdinIsTerminal()
}

// Lease serializes the decision and reservation with every other dispatcher
// operation. Prefer an already warm instance of the winning binding.
func (p *Pool) Lease(ctx context.Context, r Request) (Session, error) {
	if r.Band < 1 || r.Band > 5 || r.Repo == "" || (r.Role != "manager" && r.Role != "worker" && r.Role != "triage" && !(r.Role == "supervisor" && r.Item != "")) {
		return Session{}, errors.New("lease requires band L1-L5, repository and manager, worker, triage or item-bound supervisor role")
	}
	var result Session
	_, err := p.update(ctx, func(s *Status) error {
		if !s.settings.Yolo && unattendedCaller() {
			settingsPath := filepath.Join(p.Dir, "settings.json")
			return fmt.Errorf(`agent pool: refused to start a seat that would wait at an approval prompt: this caller is unattended and approvals are off; rerun the same command with --yolo (for example bashy sprint handoff N --to band:L4 --yolo), or set "yolo": true in %s`, settingsPath)
		}
		if r.Role == "supervisor" {
			for _, x := range s.Sessions {
				if x.Lease != "" && x.Request != nil && x.Request.Role == "supervisor" && x.Request.Item == r.Item {
					return ErrSupervised
				}
			}
		}
		if r.Workspace != "" {
			// Never steer a reused context into another owner's work. Only the
			// selected binding may start, in the new private checkout.
			for i, x := range s.Sessions {
				if x.Agent.Name == r.Binding && x.Lease == "" {
					if err := p.Backend.Stop(ctx, x); err != nil {
						return err
					}
					s.Sessions = append(s.Sessions[:i], s.Sessions[i+1:]...)
					break
				}
			}
		} else if err := p.reconcile(ctx, s); err != nil {
			return fmt.Errorf("pool health: %w; check bashy fleet pool status", err)
		}
		var warm []dispatch.Agent
		for _, x := range s.Sessions {
			if x.Lease == "" && r.Workspace == "" {
				warm = append(warm, x.Agent)
			}
		}
		item := dispatch.Item{Band: r.Band, Repo: r.Repo}
		now := time.Now()
		vendor := strings.TrimSpace(r.Vendor)
		var picks []dispatch.Assignment
		// Try independent bindings (warm and cold) before permitting a reporter's tool.
		for pass := range 2 {
			for _, options := range [][]dispatch.Agent{warm, p.candidates(s)} {
				var candidates []dispatch.Agent
				for _, a := range options {
					if r.Role == "triage" && (a.Band >= 4 || pass == 0 && slices.Contains(r.AvoidTools, a.Tool)) {
						continue
					}
					if r.Binding != "" && a.Name != r.Binding {
						continue
					}
					if matchesVendor(vendor, a) {
						candidates = append(candidates, a)
					}
				}
				picks = dispatch.Match(now, []dispatch.Item{item}, candidates, p.Limits)
				if len(picks) > 0 {
					break
				}
			}
			if len(picks) > 0 || len(r.AvoidTools) == 0 {
				break
			}
		}
		if len(picks) == 0 {
			if len(s.settings.Bindings) == 0 {
				return ErrNoBindings
			}
			if vendor != "" && !slices.ContainsFunc(p.Agents, func(a dispatch.Agent) bool {
				return slices.Contains(s.settings.Bindings, a.Name) && matchesVendor(vendor, a)
			}) {
				var unbound []dispatch.Agent
				for _, a := range p.Agents {
					if matchesVendor(vendor, a) {
						unbound = append(unbound, a)
					}
				}
				if sug := dispatch.Match(now, []dispatch.Item{item}, unbound, p.Limits); len(sug) > 0 {
					return fmt.Errorf("no enabled pool binding for vendor %q; enable one with bashy fleet pool bind %s", vendor, sug[0].Agent.Name)
				}
				if len(unbound) > 0 {
					return fmt.Errorf("no enabled pool binding for vendor %q; enable one with bashy fleet pool bind %s", vendor, unbound[0].Name)
				}
				return fmt.Errorf("no enabled pool binding for vendor %q; choose an active %s binding with bashy agent list and run bashy fleet pool bind AGENT", vendor, vendor)
			}
			cause := "no enabled binding meets the band or quota floor"
			retry := "after a qualifying binding is enabled or quota resets"
			switch {
			case s.Pressure != "" && s.Total == 0:
				cause = s.Pressure
				retry = "when host pressure clears"
			case p.Limits.RepoBusy[dispatch.RepoKey(r.Repo)] >= 3:
				cause = "repository at run cap"
				retry = "when a run finishes"
			case len(s.Sessions) >= s.Total || len(warm) < len(s.Sessions):
				var holders []string
				for _, x := range s.Sessions {
					holders = append(holders, x.ID)
				}
				cause = fmt.Sprintf("pool cap %d or qualified instances leased, holders: %s", s.Total, strings.Join(holders, ", "))
				retry = "on handback or sprint end"
			}
			for _, a := range p.Agents {
				if a.Band >= r.Band && a.Quota.ResetAt != nil && a.Quota.Headroom != nil && *a.Quota.Headroom < dispatch.QuotaFloor() {
					retry += "; quota reset " + a.Quota.ResetAt.Format(time.RFC3339)
					break
				}
			}
			return fmt.Errorf("no L%d capacity: %s; retry %s; check bashy fleet pool status", r.Band, cause, retry)
		}
		a := picks[0].Agent
		index := -1
		for i, x := range s.Sessions {
			if r.Workspace == "" && x.Lease == "" && sameBinding(x.Agent, a) {
				index = i
				break
			}
		}
		if index < 0 {
			if err := p.startIn(ctx, s, a, r); err != nil {
				return fmt.Errorf("start %s: %w; check bashy fleet pool status", a.Name, err)
			}
			index = len(s.Sessions) - 1
		}
		x := &s.Sessions[index]
		// Do not fill the last manager slot with another supervisor.
		if r.Role == "supervisor" {
			available := p.candidates(s)
			for i, other := range s.Sessions {
				if i != index && other.Lease == "" {
					available = append(available, other.Agent)
				}
			}
			if len(dispatch.Match(now, []dispatch.Item{item}, available, p.Limits)) == 0 {
				return errors.New("supervisor needs capacity for an independent manager; retry after handback")
			}
		}
		x.Lease = rand.Text()
		x.LeasedAt = time.Now().UTC()
		x.State = "leased"
		x.Request = &r
		result = *x
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return result, nil
}

func matchesVendor(vendor string, a dispatch.Agent) bool {
	return vendor == "" || strings.EqualFold(vendor, a.Tool) || strings.EqualFold(vendor, a.Provider)
}
