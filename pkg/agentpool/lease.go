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

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/teamrun"
	"golang.org/x/term"
)

var ErrSupervised = errors.New("item already has a supervisor")
var ErrNoBindings = errors.New("pool has no bindings; choose an agent with bashy agent list and run bashy fleet pool bind AGENT")

// Sessions reads the inventory without warming any agents.
func (p *Pool) Sessions() ([]Session, error) {
	s, err := p.load()
	return s.Sessions, err
}

// Inventory reads the enabled bindings and the sessions, without tokens.
func (p *Pool) Inventory() ([]string, []Session, error) {
	s, err := p.load()
	if err != nil {
		return nil, nil, err
	}
	sessions := slices.Clone(s.Sessions)
	for i := range sessions {
		if sessions[i].Lease != "" {
			sessions[i].Lease = "held"
		}
	}
	return s.settings.Bindings, sessions, nil
}

type Request struct {
	Today      bool   `json:"today,omitempty"`
	Item       string `json:"item,omitempty"`
	Branch     string `json:"-"`
	Brief      string `json:"-"` // one-shot input, never written to inventory
	Binding    string `json:"binding,omitempty"`
	Member     string `json:"member,omitempty"` // a name, nick or id; recorded as the id
	TaskTodo   string `json:"task_todo,omitempty"`
	TaskSprint int64  `json:"task_sprint,omitempty"` // display only, never grants a sprint lease
	Task       string `json:"task,omitempty"`        // one short line describing what the session is working on
	Workspace  string `json:"workspace,omitempty"`
	Band       int    `json:"band"`
	Vendor     string `json:"vendor,omitempty"`
	Repo       string `json:"repo"`
	Role       string `json:"role"`
	Sprint     int64  `json:"sprint,omitempty"`

	// For binds the lease to its holder's life and to this time limit. A
	// sprint's lease has neither: the sprint outlives whoever started it.
	For time.Duration `json:"-"`

	AllowedBindings map[string]bool `json:"-"` // nil permits any binding, including warm sessions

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

const maxTaskRunes = 140

func cleanTask(raw string) string {
	s := strings.Join(strings.Fields(raw), " ")
	r := []rune(s)
	if len(r) > maxTaskRunes {
		return string(r[:maxTaskRunes])
	}
	return s
}

// Bind enables a member by name, nick or id in settings.json.
func (p *Pool) Bind(ctx context.Context, name string) (dispatch.Agent, error) {
	agent, err := p.ResolveMember(name)
	if err != nil {
		return dispatch.Agent{}, err
	}
	canon := agent.Name
	_, err = p.update(ctx, func(s *Status) error {
		cfg := s.settings
		if slices.Contains(cfg.Bindings, canon) {
			return nil
		}
		cfg.Bindings = append(cfg.Bindings, canon)
		return p.writeJSON("settings.json", cfg)
	})
	return agent, err
}

// Unbind removes a member by name, nick or id from settings.json. It refuses
// while the member holds a working lease, naming the release command that ends it.
func (p *Pool) Unbind(ctx context.Context, name string) (dispatch.Agent, error) {
	agent, err := p.ResolveMember(name)
	if err != nil {
		return dispatch.Agent{}, err
	}
	canon := agent.Name
	id := memberID(agent)
	_, err = p.update(ctx, func(s *Status) error {
		for _, x := range s.Sessions {
			if x.Lease != "" && (x.Agent.Name == canon || memberID(x.Agent) == id) {
				file := p.leaseFile(x.ID)
				return fmt.Errorf("member %s is still working on %s; end it first with bashy fleet pool release --lease-file %q", canon, x.ID, file)
			}
		}
		cfg := s.settings
		next := make([]string, 0, len(cfg.Bindings))
		for _, b := range cfg.Bindings {
			if b != canon {
				next = append(next, b)
			}
		}
		cfg.Bindings = next
		return p.writeJSON("settings.json", cfg)
	})
	return agent, err
}

// ErrNotWorking is the answer of StopMember for a member with no session.
var ErrNotWorking = errors.New("not working right now")

// StopMember ends the working session of a member through the pool's own
// Release path so the inventory record stays consistent. It is intended for
// the owner's explicit stop action on the Team page.
func (p *Pool) StopMember(ctx context.Context, name string) (string, error) {
	agent, err := p.ResolveMember(name)
	if err != nil {
		return "", err
	}
	s, err := p.load()
	if err != nil {
		return "", err
	}
	id := memberID(agent)
	for _, x := range s.Sessions {
		if x.Lease != "" && (x.Agent.Name == agent.Name || memberID(x.Agent) == id) {
			if err := p.Release(ctx, x.Lease); err != nil {
				return "", err
			}
			return x.ID, nil
		}
	}
	return "", fmt.Errorf("member %s: %w", agent.Name, ErrNotWorking)
}

// Lease serializes the decision and reservation with every other dispatcher
// operation. Prefer an already warm instance of the winning binding.
func (p *Pool) Lease(ctx context.Context, r Request) (Session, error) {
	r.Today = false
	return p.lease(ctx, r)
}

// LeaseForOwner is called after sign-in by the owner console or after
// terminal proof. A web server has no tty, but its person is present.
// Always override the pool default, including when the box is unchecked.
func (p *Pool) LeaseForOwner(ctx context.Context, r Request, unattended bool) (Session, error) {
	if r.Member == "" || cleanTask(r.Task) == "" || r.Role != "worker" {
		return Session{}, errors.New("choose a member and purpose with bashy fleet pool lease --help")
	}
	r.Today = true
	ctx = context.WithValue(ctx, projectKey{}, r.Repo)
	return p.lease(context.WithValue(ctx, yoloKey{}, unattended), r)
}

// LeaseManagerForOwner starts a sprint's next manager for the signed-in owner.
// Approvals follow the pool's own setting, as they do for the command.
func (p *Pool) LeaseManagerForOwner(ctx context.Context, r Request) (Session, error) {
	if r.Member == "" || r.Sprint < 1 || r.Role != "manager" {
		return Session{}, errors.New("choose a member and a sprint with bashy sprint handoff --help")
	}
	r.Today = true
	return p.lease(context.WithValue(ctx, projectKey{}, r.Repo), r)
}

func (p *Pool) lease(ctx context.Context, r Request) (Session, error) {
	r.Task = cleanTask(r.Task)
	r.TaskTodo = room.TaskTodo(r.Task)
	if r.Sprint == 0 {
		r.TaskSprint = room.TaskSprint(r.Task)
	}
	if r.Member != "" {
		a, err := p.ResolveMember(r.Member)
		if err != nil {
			return Session{}, err
		}
		r.Member, r.Binding, r.Band = memberID(a), a.Name, max(1, a.Band)
	}
	if r.Band < 1 || r.Band > 5 || r.Repo == "" || (r.Role != "manager" && r.Role != "worker" && r.Role != "triage" && !(r.Role == "supervisor" && r.Item != "")) {
		return Session{}, errors.New("lease requires band L1-L5, repository and manager, worker, triage or item-bound supervisor role")
	}
	// Read the board before taking the pool lock. Seat resolution can
	// itself consult the pool.
	waitingFor, err := waitingForManager(r.Sprint)
	if err != nil {
		return Session{}, err
	}
	var result Session
	_, err = p.update(ctx, func(s *Status) error {
		by, _ := proveCaller()
		gate, e := teamrun.Load()
		if e != nil {
			return e
		}
		if gate.BlockedCaller(by.Session) {
			return errors.New("this manager is not taking new work")
		}
		waiting := func(name string) bool {
			if gate.Held(name) {
				return true
			}
			manager := waitingFor[name]
			return manager != "" && slices.Contains(s.settings.Bindings, manager)
		}
		if waiting(r.Binding) {
			return fmt.Errorf("%s is waiting for its manager to return", r.Binding)
		}
		if !r.Today && !s.settings.Yolo && unattendedCaller() {
			settingsPath := filepath.Join(p.Dir, "settings.json")
			return fmt.Errorf(`agent pool: refused to start a seat that would wait at an approval prompt: this caller is unattended and approvals are off; rerun the same command with --yolo (for example bashy sprint handoff N --to band:L4 --yolo), or set "yolo": true in %s`, settingsPath)
		}
		if r.Today {
			// An owner's start skips reconcile below. A session that a restart
			// of the computer ended must not refuse the member's next one.
			kept := make([]Session, 0, len(s.Sessions))
			for _, x := range s.Sessions {
				if x.Lease != "" && memberID(x.Agent) == r.Member {
					dropped, err := p.dropGone(ctx, x)
					if err != nil {
						return fmt.Errorf("could not clear the ended session %s: %w; check bashy fleet pool status", x.ID, err)
					}
					if dropped {
						continue
					}
				}
				kept = append(kept, x)
			}
			s.Sessions = kept
		}
		if r.Member != "" {
			if !slices.Contains(s.settings.Bindings, r.Binding) {
				return fmt.Errorf("member %s is not enabled on this outpost; enable it with bashy fleet pool bind %s", r.Binding, r.Binding)
			}
			for _, x := range s.Sessions {
				if x.Lease != "" && memberID(x.Agent) == r.Member {
					return fmt.Errorf("member %s is already leased as %s; wait for its holder to end it (bashy fleet pool release), or message it with bashy mb send %s", r.Binding, x.ID, x.ID)
				}
			}
		}
		if r.Role == "supervisor" {
			for _, x := range s.Sessions {
				if x.Lease != "" && x.Request != nil && x.Request.Role == "supervisor" && x.Request.Item == r.Item {
					return ErrSupervised
				}
			}
		}
		if r.Workspace != "" || r.Today {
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
					if waiting(a.Name) || r.AllowedBindings != nil && !r.AllowedBindings[a.Name] {
						continue
					}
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
					if matchesVendor(vendor, a) && (r.AllowedBindings == nil || r.AllowedBindings[a.Name]) {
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
		x.Lease, x.Holder, x.HolderStart = rand.Text(), by.Session, by.Start
		x.LeasedAt = time.Now().UTC()
		if r.For > 0 {
			x.Expires = x.LeasedAt.Add(r.For)
		}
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

// DefaultDir is the local outpost's pool directory.
func DefaultDir() (string, error) {
	home := os.Getenv("BASHY_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".bashy")
	}
	return filepath.Join(home, "fleet", "pool"), nil
}

// LeasedMember names the member a session was leased as. A warm session, and
// one leased by band, works for no member in particular.
func LeasedMember(dir, session string) (string, bool) {
	sessions, err := (&Pool{Dir: dir}).Sessions()
	if err != nil {
		return "", false
	}
	for _, x := range sessions {
		if x.ID == session && x.Lease != "" && x.leaseOver(time.Now()) == "" && x.Request != nil && x.Request.Member != "" {
			return x.Agent.Name, true
		}
	}
	return "", false
}

// holderLive reports whether that very session still runs, not a later one of
// the same name; a var for tests.
var holderLive = func(id, start string) bool {
	c, ok, err := room.Find(id)
	return err != nil || ok && c.ID == id && c.HolderStart == start
}

// leaseOver says why a bound lease has ended, or "".
func (x Session) leaseOver(now time.Time) string {
	switch {
	case x.Lease == "" || x.Expires.IsZero():
		return ""
	case !now.Before(x.Expires):
		return "the lease reached its time limit"
	case x.Holder != "" && !holderLive(x.Holder, x.HolderStart):
		return "the session that held the lease has ended"
	}
	return ""
}

// SeatRank reports the highest seat a session holds: "host" for the assistant
// or the steward, "manager" for a sprint's manager. pkg/team installs it.
var SeatRank = func(names []string) string { return "" }

// LapsedSeat names a seat the session held until it lapsed, and the command
// that takes it again. pkg/team installs it.
var LapsedSeat = func(names []string) (label, retake string) { return "", "" }

var proveCaller = bus.ProveCaller

// mayLease refuses a lease that would lift its caller: an agent leases only
// for a role below its own. A sprint handoff has its own rule in pkg/weave.
func (p *Pool) mayLease(role string) error {
	c, err := proveCaller()
	rank, err := p.callerRank(c, err)
	if err != nil {
		return err
	}
	switch {
	case rank == "person", rank == "host", rank == "manager" && role == "worker":
		return nil
	case rank == "manager":
		return errors.New("a manager does not lease another manager; pass the sprint on with bashy sprint handoff N --to band:L4")
	}
	if label, retake := LapsedSeat(callerNames(c)); label != "" {
		return fmt.Errorf("your seat %s has lapsed; take it again with %s, then repeat the lease", label, retake)
	}
	return errors.New("a worker leases nobody; ask your manager for one with bashy mb send conductor:N TEXT, or bashy mb send steward TEXT")
}

// MayAppoint decides who may lease a sprint's next manager, besides the
// sprint's current one: the person, a host seat or a leased supervisor.
func (p *Pool) MayAppoint(c bus.ProvenCaller, proof error) error {
	rank, err := p.callerRank(c, proof)
	if err != nil {
		return err
	}
	if rank == "person" || rank == "host" || rank == "supervisor" {
		return nil
	}
	return errors.New("only the sprint's manager, its supervisor, a host seat or the person leases its next manager; ask one with bashy mb send conductor:N TEXT, or bashy mb send steward TEXT")
}

// callerRank is "person", the highest seat the session holds, or the role of
// the lease it runs under.
func (p *Pool) callerRank(c bus.ProvenCaller, proof error) (string, error) {
	if proof != nil {
		return "", fmt.Errorf("lease refused: %w; run it in your own terminal or in a session bashy launched", proof)
	}
	if c.Person {
		return "person", nil
	}
	if rank := SeatRank(callerNames(c)); rank != "" {
		return rank, nil
	}
	sessions, err := p.Sessions()
	if err != nil {
		return "", err
	}
	for _, x := range sessions {
		if c.Session != "" && x.ID == c.Session && x.Lease != "" && x.Request != nil {
			return x.Request.Role, nil
		}
	}
	return "", nil
}

func callerNames(c bus.ProvenCaller) []string { return append([]string{c.Session}, c.Names...) }

// HoldsLease reports whether the holder session, started at start, has a
// running lease on session.
func HoldsLease(session, holder, start string) bool {
	dir, err := DefaultDir()
	if err != nil || holder == "" || start == "" {
		return false
	}
	sessions, err := (&Pool{Dir: dir}).Sessions()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(sessions, func(x Session) bool {
		return x.ID == session && x.Lease != "" && x.Holder == holder && x.HolderStart == start && x.leaseOver(time.Now()) == ""
	})
}

// memberID falls back to the name for a session saved before ids were kept.
func memberID(a dispatch.Agent) string {
	if a.MemberID != "" {
		return a.MemberID
	}
	return a.Name
}

// ResolveMember resolves an exact name or id first, then a nick in any case.
func (p *Pool) ResolveMember(name string) (dispatch.Agent, error) {
	name = strings.TrimSpace(name)
	var nicks []dispatch.Agent
	for _, a := range p.Agents {
		if a.Name == name || a.MemberID != "" && a.MemberID == name {
			return a, nil
		}
		if a.Nick != "" && strings.EqualFold(a.Nick, name) {
			nicks = append(nicks, a)
		}
	}
	switch len(nicks) {
	case 1:
		return nicks[0], nil
	case 0:
		return dispatch.Agent{}, fmt.Errorf("no active steerable member %q; choose one with bashy agent roster", name)
	}
	var names []string
	for _, a := range nicks {
		names = append(names, a.Name)
	}
	return dispatch.Agent{}, fmt.Errorf("%q names several members: %s; repeat with one of these names", name, strings.Join(names, ", "))
}

func matchesVendor(vendor string, a dispatch.Agent) bool {
	return vendor == "" || strings.EqualFold(vendor, a.Tool) || strings.EqualFold(vendor, a.Provider)
}

// TodaySessions rejects an inconsistent inventory instead of selecting a
// conversation by iteration order. Inventory has already removed lease tokens.
func TodaySessions(sessions []Session) ([]Session, error) {
	var out []Session
	seen := map[string]bool{}
	for _, x := range sessions {
		if x.Lease == "" || x.Request == nil || !x.Request.Today {
			continue
		}
		if seen[x.Agent.Name] {
			return nil, fmt.Errorf("multiple Brief sessions for %s. Check bashy fleet pool status", x.Agent.Name)
		}
		seen[x.Agent.Name] = true
		out = append(out, x)
	}
	return out, nil
}

type projectKey struct{}

// TodayProject is set only for an owner launch. A warm session may be in a
// different checkout or have a different unattended setting.
func TodayProject(ctx context.Context) string {
	root, _ := ctx.Value(projectKey{}).(string)
	return root
}

// A stopped manager can hold a worker only for the sprint it still
// manages. A vacant, transferred or ended seat cannot hold up a lease.
func waitingForManager(sprint int64) (map[string]string, error) {
	if sprint <= 0 || role.SprintSeats == nil {
		return nil, nil
	}
	st, err := teamrun.Load()
	if err != nil || st.Named == nil {
		return nil, err
	}
	seats, err := role.SprintSeats(time.Now())
	if err != nil {
		return nil, err
	}
	for _, seat := range seats {
		if seat.Number != sprint || !seat.Open || seat.Ended || seat.Holder == "" {
			continue
		}
		waiting := map[string]string{}
		for _, a := range st.Named.Agents {
			if a.Back != "" || a.State == teamrun.Failed || seat.Holder != a.Name && seat.Holder != a.ID {
				continue
			}
			for _, w := range a.Workers {
				if w.Sprint == 0 || w.Sprint == sprint {
					waiting[w.Name] = a.Name
				}
			}
		}
		return waiting, nil
	}
	return nil, nil
}
