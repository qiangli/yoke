package team

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// Member is one lasting identity on the team: who it is, the seats it holds
// and the session it works in now. State is leased, warm or live with a
// session, and idle without one.
type Member struct {
	Level   int            `json:"level,omitempty"`
	Label   string         `json:"label,omitempty"`
	ID      string         `json:"id,omitempty"`
	Name    string         `json:"name"`
	Nick    string         `json:"nick,omitempty"`
	Tool    string         `json:"tool,omitempty"`
	Model   string         `json:"model,omitempty"`
	Bench   bool           `json:"bench"` // the person enabled it for leases
	Seats   []string       `json:"seats"`
	State   string         `json:"state"`
	Role    string         `json:"role,omitempty"` // the role it is leased in
	Session string         `json:"session,omitempty"`
	Sprint  int64          `json:"sprint,omitempty"`
	Task    string         `json:"task,omitempty"`
	Since   time.Time      `json:"since,omitzero"`
	Turn    *room.TurnStop `json:"turn,omitempty"`
}

// PeekMembers returns the pool and session inventory without loading the
// reporting graph. Loading that graph can renew or release an assistant
// hold. Remote display reads must never participate in seat maintenance.
func PeekMembers() ([]Member, error) { return members(nil) }

// members joins the enabled bindings, the seat holders and the live sessions.
// A session without a lease by name still belongs to its member; a member
// with several sessions has one row for each.
func members(g graph) ([]Member, error) {
	dir, err := agentpool.DefaultDir()
	if err != nil {
		return nil, err
	}
	bench, sessions, err := (&agentpool.Pool{Dir: dir}).Inventory()
	if err != nil {
		return nil, fmt.Errorf("read the member pool: %w; check it with bashy fleet pool status", err)
	}
	cards, err := room.PeekMembers()
	if err != nil {
		return nil, fmt.Errorf("read the live sessions: %w; check them with bashy chat sessions", err)
	}
	cat := fleet.New()
	label := fleet.Labels()
	rows := []Member{}
	row := func(name string) Member {
		m := Member{Name: name, State: "idle", Bench: slices.Contains(bench, name), Seats: []string{}}
		if a, ok := cat.Agent(name); ok {
			m.ID, m.Name, m.Nick, m.Tool, m.Model = a.ID, a.Name, a.NickName(), a.Tool, a.Model
			display := label(a.Name)
			m.Level, m.Label = display.Level, display.Text()
			m.Bench = m.Bench || slices.Contains(bench, a.Name)
		}
		return m
	}
	for _, x := range sessions {
		m := row(x.Agent.Name)
		m.Session, m.State = x.ID, "warm"
		if x.Lease != "" {
			m.State = "leased"
			m.Since = x.LeasedAt
			if x.Request != nil {
				m.Role, m.Sprint, m.Task = x.Request.Role, x.Request.Sprint, x.Request.Task
			}
		}
		rows = append(rows, m)
	}
	for _, name := range bench {
		m := row(name)
		if !slices.ContainsFunc(rows, func(r Member) bool { return r.Name == m.Name }) {
			rows = append(rows, m)
		}
	}
	for _, label := range sortedLabels(g) {
		entry := g[label]
		if entry.Holder == "" || label == "owner" {
			continue
		}
		holder := entry.Holder
		if entry.instance != "" {
			if inst, err := bus.InstanceStoreFn().Get(entry.instance); err == nil {
				holder = inst.Label
				if _, known := cat.Agent(holder); !known {
					holder = inst.Family
				}
			}
		}
		i := slices.IndexFunc(rows, func(r Member) bool { return r.Session != "" && r.Session == holder })
		if i < 0 {
			m := row(holder)
			i = slices.IndexFunc(rows, func(r Member) bool { return r.Name == m.Name })
			if i < 0 {
				if m.ID == "" { // a seat can name something that is no member
					continue
				}
				rows, i = append(rows, m), len(rows)
			}
		}
		rows[i].Seats = append(rows[i].Seats, label)
		if n, ok := strings.CutPrefix(label, "conductor:"); ok && rows[i].Sprint == 0 {
			rows[i].Sprint, _ = strconv.ParseInt(n, 10, 64)
		}
	}
	now := time.Now()
	for i := range rows {
		if rows[i].Session != "" {
			for _, c := range cards {
				if c.ID == rows[i].Session { // not another session of the same name
					if c.Turn.Active(now) {
						rows[i].Turn = c.Turn
					}
					break
				}
			}
			continue
		}
		for _, c := range cards {
			if c.Member == rows[i].Name || c.ID == rows[i].Name {
				rows[i].Session, rows[i].State = c.ID, "live"
				if c.Turn.Active(now) {
					rows[i].Turn = c.Turn
				}
				break
			}
		}
	}
	slices.SortFunc(rows, func(a, b Member) int {
		return strings.Compare(a.Name+"\x00"+a.Session, b.Name+"\x00"+b.Session)
	})
	return rows, nil
}

// inScope keeps a member that holds one of the shown seats or works on the
// sprint the scope names.
func (m Member) inScope(scope string, roles []Link) bool {
	if scope == "" || m.Sprint > 0 && scope == fmt.Sprintf("sprint:%d", m.Sprint) {
		return true
	}
	return slices.ContainsFunc(roles, func(l Link) bool { return slices.Contains(m.Seats, l.Label) })
}

func (m Member) line() string {
	name := m.Name
	if m.Nick != "" && m.Nick != m.Name {
		name = m.Nick + " (" + m.Name + ")"
	}
	s := fmt.Sprintf("member %s  %s:%s  %s", name, m.Tool, m.Model, m.State)
	if m.Role != "" {
		s += " as " + m.Role
	}
	if m.Session != "" {
		s += ", session " + m.Session
	}
	if m.Sprint > 0 {
		s += fmt.Sprintf(", sprint %d", m.Sprint)
	}
	if m.Turn.Active(time.Now()) {
		s += ", " + m.Turn.String()
	}
	return s
}
