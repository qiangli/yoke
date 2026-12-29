// Package agentpool manages the local outpost's opt-in inventory of live,
// steerable sessions. Only the dispatcher owns process lifetime.
package agentpool

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/dispatch"
)

type Backend interface {
	Start(context.Context, dispatch.Agent) (Session, error)
	Probe(context.Context, Session) error
	Stop(context.Context, Session) error
}

// GoneBackend is implemented by a backend that can tell when a session's
// holder process no longer exists.
type GoneBackend interface {
	Gone(Session) bool
}

type Session struct {
	Yolo        bool           `json:"yolo,omitempty"`
	ID          string         `json:"id"`
	PID         int            `json:"pid"`
	StartID     string         `json:"start_id,omitempty"`
	Agent       dispatch.Agent `json:"agent"`
	State       string         `json:"state"`
	LeasedAt    time.Time      `json:"leased_at,omitempty"`
	Lease       string         `json:"lease"`
	Holder      string         `json:"holder,omitempty"`       // the session that leased it
	HolderStart string         `json:"holder_start,omitempty"` // its process start, so a later session of that name is not the holder
	Expires     time.Time      `json:"expires,omitzero"`       // set on a lease bound to its holder
	Request     *Request       `json:"request,omitempty"`
}

// Host describes free resources, with CPU measured in cores.
type Host struct {
	MemoryBytes, DiskBytes uint64
	CPU                    float64
	Measured               bool
}

type Pool struct {
	Dir     string
	Backend Backend
	Agents  []dispatch.Agent
	Host    Host
	Limits  dispatch.Limits
}

type Bounds struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// DefaultBounds keeps no warm instance: used as a command, the pool starts one
// on demand for a lease and stops it on release. An outpost that runs the pool
// as a service sets its own bounds per bound vendor, such as min 1 and max 3.
var DefaultBounds = Bounds{Min: 0, Max: 1}

func (b *Bounds) UnmarshalJSON(data []byte) error {
	// An owner can override either bound independently.
	type limits Bounds
	v := limits(DefaultBounds)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return err
	}
	*b = Bounds(v)
	return nil
}

type Settings struct {
	Yolo        bool              `json:"yolo,omitempty"`
	Bindings    []string          `json:"bindings"`
	Vendors     map[string]Bounds `json:"vendors"`
	Total       int               `json:"total"`
	MemoryBytes uint64            `json:"memory_bytes"`
	DiskBytes   uint64            `json:"disk_bytes"`
	CPU         float64           `json:"cpu"`
}

type Status struct {
	Sessions []Session         `json:"sessions"`
	Vendors  map[string]Bounds `json:"vendors"`
	Total    int               `json:"total"`
	Venue    map[string]string `json:"venue,omitempty"`
	Pressure string            `json:"pressure,omitempty"`
	enabled  []dispatch.Agent
	settings Settings
}

// The inventory is private to one outpost. Only bindings the owner names in
// settings.json are candidates, even if other agent binaries are installed.
func (p *Pool) load() (Status, error) {
	s := Status{Sessions: []Session{}, Vendors: map[string]Bounds{}}
	data, err := os.ReadFile(filepath.Join(p.Dir, "state.json"))
	if err == nil {
		if err = json.Unmarshal(data, &s); err != nil {
			return s, fmt.Errorf("pool state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	if err := p.restoreToday(&s); err != nil {
		return s, err
	}
	if s.Venue == nil {
		s.Venue = map[string]string{}
	}
	cfg := Settings{Total: 8, MemoryBytes: 512 << 20, DiskBytes: 256 << 20, CPU: .25}
	data, err = os.ReadFile(filepath.Join(p.Dir, "settings.json"))
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if !json.Valid(data) {
			return s, errors.New("invalid pool settings.json")
		}
		if err = dec.Decode(&cfg); err != nil {
			return s, fmt.Errorf("pool settings: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return s, err
	}
	if cfg.Total < 0 || cfg.CPU <= 0 || cfg.MemoryBytes == 0 || cfg.DiskBytes == 0 {
		return s, errors.New("pool settings require total >= 0 and positive cpu, memory_bytes and disk_bytes")
	}
	for vendor, b := range cfg.Vendors {
		if b.Min < 0 || b.Max < b.Min {
			return s, fmt.Errorf("pool settings for %s require 0 <= min <= max", vendor)
		}
	}
	s.settings = cfg
	s.Total = cfg.Total
	s.Pressure = p.Limits.HostBlocked
	h := p.Host
	switch {
	case s.Pressure != "":
		s.Total = 0
	case !h.Measured:
		s.Total = 0
		s.Pressure = "host resources unmeasured"
	default:
		s.Total = int(min(uint64(cfg.Total), h.MemoryBytes/cfg.MemoryBytes, h.DiskBytes/cfg.DiskBytes))
		if slots := math.Floor(h.CPU / cfg.CPU); slots < float64(s.Total) {
			s.Total = max(0, int(slots))
		}
		if s.Total < cfg.Total {
			var limits []string
			if math.Floor(h.CPU/cfg.CPU) <= float64(s.Total) {
				limits = append(limits, fmt.Sprintf("CPU %g cores available, %g per seat", h.CPU, cfg.CPU))
			}
			if h.MemoryBytes/cfg.MemoryBytes == uint64(s.Total) {
				limits = append(limits, fmt.Sprintf("memory %d bytes available, %d per seat", h.MemoryBytes, cfg.MemoryBytes))
			}
			if h.DiskBytes/cfg.DiskBytes == uint64(s.Total) {
				limits = append(limits, fmt.Sprintf("disk %d bytes available, %d per seat", h.DiskBytes, cfg.DiskBytes))
			}
			s.Pressure = "limited by " + strings.Join(limits, ", ")
		}
	}
	s.Vendors = map[string]Bounds{}
	for _, a := range p.Agents {
		if !slices.Contains(cfg.Bindings, a.Name) {
			continue
		}
		b, ok := cfg.Vendors[a.Tool]
		if !ok {
			b = DefaultBounds
		}
		if cap, ok := p.Limits.VendorMax[a.Tool]; ok {
			b.Max = min(b.Max, max(0, cap-p.Limits.VendorBusy[a.Tool]))
		}
		b.Max = min(b.Max, s.Total)
		b.Min = min(b.Min, b.Max)
		s.Vendors[a.Tool] = b
		if a.Quota.Headroom != nil && *a.Quota.Headroom <= 0 {
			continue
		}
		if len(dispatch.Match(time.Now(), []dispatch.Item{{}}, []dispatch.Agent{a}, p.Limits)) == 0 {
			continue
		}
		s.enabled = append(s.enabled, a)
	}
	// Count each account only once even when multiple models share it.
	for tool, b := range s.Vendors {
		available := 0
		accounts := map[string]bool{}
		for _, a := range s.enabled {
			if a.Tool != tool || accounts[a.Quota.Account] {
				continue
			}
			accounts[a.Quota.Account] = true
			if a.Quota.SuggestedWorkers == nil {
				available = b.Max
				break
			}
			available += min(b.Max-available, max(0, *a.Quota.SuggestedWorkers))
		}
		b.Max = available
		b.Min = min(b.Min, b.Max)
		s.Vendors[tool] = b
	}
	for i := range s.Sessions {
		x := &s.Sessions[i]
		x.State = "idle"
		if x.Lease != "" {
			x.State = "leased"
		}
		for _, a := range s.enabled {
			if sameBinding(x.Agent, a) {
				x.Agent = a
				break
			}
		}
	}
	return s, nil
}

func sameBinding(a, b dispatch.Agent) bool {
	return a.Name == b.Name && a.Tool == b.Tool && a.Model == b.Model
}

func (p *Pool) save(s *Status) error {
	// A legacy writer drops Request.Today. Keep a second copy keyed by
	// session and lease, so a recycled process cannot inherit a seat.
	seats := map[string]todaySeat{}
	for _, x := range s.Sessions {
		if x.Request != nil && x.Request.Today && x.Lease != "" {
			seats[x.ID] = todaySeatFor(x)
		}
	}
	if len(seats) > 0 {
		if err := p.writeJSON("today-seats.json", seats); err != nil {
			return err
		}
	} else if err := os.Remove(filepath.Join(p.Dir, "today-seats.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return p.writeJSON("state.json", s)
}

func (p *Pool) writeJSON(name string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(p.Dir, ".pool-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(p.Dir, name))
}

// Serialize read/modify/write across processes. Keep completed lifecycle changes
// even if another vendor failed during the same pass.
func (p *Pool) update(ctx context.Context, fn func(*Status) error) (Status, error) {
	if p.Dir == "" || p.Backend == nil {
		return Status{}, errors.New("pool directory and backend required")
	}
	if err := os.MkdirAll(p.Dir, 0700); err != nil {
		return Status{}, err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(p.Dir, "pool.lock"), 30*time.Second, lockfile.Holder{Intent: "fleet pool"})
	if err != nil {
		return Status{}, err
	}
	defer lock.Release()
	if err = ctx.Err(); err != nil {
		return Status{}, err
	}
	s, err := p.load()
	if err != nil {
		return s, err
	}
	if override, ok := ctx.Value(yoloKey{}).(bool); ok {
		s.settings.Yolo = override
	}
	err = fn(&s)
	for i := range s.Sessions {
		if s.Sessions[i].Lease != "" {
			s.Sessions[i].State = "leased"
		}
	}
	return s, errors.Join(err, p.save(&s))
}

func (s *Status) count(vendor string) int {
	n := 0
	for _, x := range s.Sessions {
		if x.Agent.Tool == vendor {
			n++
		}
	}
	return n
}

// room checks account, vendor and outpost caps against the current inventory.
func (s *Status) room(a dispatch.Agent) bool {
	if len(s.Sessions) >= s.Total || s.count(a.Tool) >= s.Vendors[a.Tool].Max {
		return false
	}
	limit := a.Quota.SuggestedWorkers
	if limit == nil {
		return true
	}
	n := 0
	for _, x := range s.Sessions {
		if x.Agent.Quota.Account == a.Quota.Account {
			n++
		}
	}
	return n < *limit
}

func (p *Pool) candidates(s *Status) []dispatch.Agent {
	var out []dispatch.Agent
	for _, a := range s.enabled {
		if s.room(a) {
			out = append(out, a)
		}
	}
	return out
}

func (p *Pool) start(ctx context.Context, s *Status, a dispatch.Agent) error {
	return p.startIn(ctx, s, a, Request{})
}

type WorkspaceBackend interface {
	StartIn(context.Context, dispatch.Agent, Request) (Session, error)
}

func (p *Pool) startIn(ctx context.Context, s *Status, a dispatch.Agent, r Request) error {
	if !slices.ContainsFunc(p.candidates(s), func(b dispatch.Agent) bool { return sameBinding(a, b) }) {
		return fmt.Errorf("pool capacity unavailable for %s", a.Name)
	}
	var x Session
	var err error
	ctx = context.WithValue(ctx, yoloKey{}, s.settings.Yolo)
	if r.Workspace == "" {
		x, err = p.Backend.Start(ctx, a)
	} else if b, ok := p.Backend.(WorkspaceBackend); ok {
		x, err = b.StartIn(ctx, a, r)
	} else {
		return errors.New("pool backend cannot isolate workspaces")
	}
	if err != nil {
		s.Venue[a.Name] = err.Error()
		return err
	}
	x.Yolo = s.settings.Yolo
	x.Agent = a
	x.State = "idle"
	s.Sessions = append(s.Sessions, x)
	if err = p.save(s); err != nil {
		s.Sessions = s.Sessions[:len(s.Sessions)-1]
		return errors.Join(err, p.Backend.Stop(context.WithoutCancel(ctx), x))
	}
	return nil
}

func (p *Pool) Reconcile(ctx context.Context) (Status, error) {
	return p.update(ctx, func(s *Status) error { return p.reconcile(ctx, s) })
}

// dropGone ends a lease whose holder process no longer exists. It can never be
// handed back; left in place it holds the member, and the vendor at its max,
// for good.
func (p *Pool) dropGone(ctx context.Context, x Session) (bool, error) {
	gone, _ := p.Backend.(GoneBackend)
	if gone == nil || x.Lease == "" || !gone.Gone(x) {
		return false, nil
	}
	if err := p.Backend.Stop(ctx, x); err != nil {
		return false, err
	}
	_ = os.Remove(p.leaseFile(x.ID))
	return true, nil
}

// Retain active leases first, even if the host is under pressure. Only idle
// instances may be removed to satisfy the newly measured caps.
func (p *Pool) reconcile(ctx context.Context, s *Status) error {
	s.Venue = map[string]string{}
	old := s.Sessions
	s.Sessions = make([]Session, 0, len(old))
	var failures []error
	for _, x := range old {
		if x.Lease == "" {
			continue
		}
		if dropped, err := p.dropGone(ctx, x); dropped {
			s.Venue[x.ID] = "leased session exited; its lease was dropped"
			continue
		} else if err != nil {
			failures = append(failures, err)
		}
		if why := x.leaseOver(time.Now()); why != "" {
			if err := p.Backend.Stop(ctx, x); err == nil {
				_ = os.Remove(p.leaseFile(x.ID))
				s.Venue[x.ID] = why
				continue
			} else {
				failures = append(failures, err)
			}
		}
		s.Sessions = append(s.Sessions, x)
	}
	for _, x := range old {
		if x.Lease != "" {
			continue
		}
		// A warm process retains the approval policy it launched with.
		if x.Yolo == s.settings.Yolo && s.room(x.Agent) && slices.ContainsFunc(s.enabled, func(a dispatch.Agent) bool { return sameBinding(a, x.Agent) }) {
			if err := p.Backend.Probe(ctx, x); err == nil || ctx.Err() != nil {
				s.Sessions = append(s.Sessions, x)
				continue
			} else {
				s.Venue[x.ID] = err.Error()
			}
		}
		if err := p.Backend.Stop(ctx, x); err != nil {
			s.Venue[x.ID] = err.Error()
			s.Sessions = append(s.Sessions, x)
			failures = append(failures, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Fill one slot per vendor per round so a large minimum cannot starve
	// another vendor before it has any warm capacity.
	failed := map[string]bool{}
	for {
		progressed := false
		seen := map[string]bool{}
		for _, a := range s.enabled {
			if len(s.Sessions) >= s.Total {
				break
			}
			if seen[a.Tool] || failed[a.Name] || s.count(a.Tool) >= s.Vendors[a.Tool].Min {
				continue
			}
			// An earlier successful start may have taken the last slot of
			// an account shared across several vendors.
			if !s.room(a) {
				continue
			}
			if err := p.start(ctx, s, a); err != nil {
				failed[a.Name] = true
				failures = append(failures, err)
				continue
			}
			seen[a.Tool] = true
			progressed = true
		}
		if !progressed {
			break
		}
	}
	return errors.Join(failures...)
}

// Release destroys the leased context before allowing a replacement.
func (p *Pool) Release(ctx context.Context, lease string) error {
	if lease == "" {
		return errors.New("pool release requires a lease")
	}
	_, err := p.update(ctx, func(s *Status) error {
		for i, x := range s.Sessions {
			if x.Lease != lease {
				continue
			}
			// A handback runs inside the leased session, and stopping it ends
			// the caller. Persist the release first; restore it if Stop fails.
			s.Sessions = slices.Delete(s.Sessions, i, i+1)
			if err := p.save(s); err != nil {
				s.Sessions = slices.Insert(s.Sessions, i, x)
				return err
			}
			if err := p.Backend.Stop(ctx, x); err != nil {
				s.Sessions = slices.Insert(s.Sessions, i, x)
				return err
			}
			_ = os.Remove(p.leaseFile(x.ID))
			if x.Request != nil && x.Request.Workspace != "" {
				return nil
			}
			return p.reconcile(ctx, s)
		}
		return nil
	})
	return err
}

type todaySeat struct {
	LeaseDigest         [sha256.Size]byte
	Name, Start, Member string
}

func todaySeatFor(x Session) todaySeat {
	return todaySeat{LeaseDigest: sha256.Sum256([]byte(x.Lease)), Name: x.Agent.Name, Start: x.StartID, Member: x.Request.Member}
}

func (p *Pool) restoreToday(s *Status) error {
	if len(s.Sessions) == 0 {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(p.Dir, "today-seats.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var seats map[string]todaySeat
	if err = json.Unmarshal(data, &seats); err != nil {
		return err
	}
	for _, x := range s.Sessions {
		if x.Request != nil && x.Lease != "" && seats[x.ID] == todaySeatFor(x) {
			x.Request.Today = true
		}
	}
	return nil
}
