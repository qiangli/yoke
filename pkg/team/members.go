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
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
)

// Member is one lasting identity on the team: who it is, the seats it holds
// and the session it works in now. State is leased, warm or live with a
// session, and idle without one.
type Member struct {
	LeaseSprint  int64          `json:"-"`
	Todo         string         `json:"todo,omitempty"`
	Joined       time.Time      `json:"-"`
	Activity     string         `json:"activity"`
	LastOutput   time.Time      `json:"last_output,omitzero"`
	FreeSince    time.Time      `json:"free_since,omitzero"`
	Starter      string         `json:"starter,omitempty"`
	ReportsTo    string         `json:"reports_to,omitempty"`
	AssignedBoss string         `json:"assigned_boss,omitempty"`
	OneShot      bool           `json:"one_shot,omitempty"`
	WindowKey    string         `json:"-"`
	Level        int            `json:"level,omitempty"`
	Label        string         `json:"label,omitempty"`
	ID           string         `json:"id,omitempty"`
	Name         string         `json:"name"`
	Nick         string         `json:"nick,omitempty"`
	Tool         string         `json:"tool,omitempty"`
	Model        string         `json:"model,omitempty"`
	Bench        bool           `json:"bench"` // the person enabled it for leases
	Seats        []string       `json:"seats"`
	State        string         `json:"state"`
	Role         string         `json:"role,omitempty"` // the role it is leased in
	Session      string         `json:"session,omitempty"`
	Sprint       int64          `json:"sprint,omitempty"`
	Task         string         `json:"task,omitempty"`
	Since        time.Time      `json:"since,omitzero"`
	Turn         *room.TurnStop `json:"turn,omitempty"`
	Badge        *Badge         `json:"badge,omitempty"`
	display      fleet.AgentLabel
}

// PeekMembers returns the pool and session inventory without loading the
// reporting graph. Loading that graph can renew or release an assistant
// hold. Remote display reads must never participate in seat maintenance.
func PeekMembers() ([]Member, error) { return members(nil) }

// starterName turns what a launch recorded about its starter into a member's
// name. A pool session's card names no member; its inventory row does. An
// address nobody answers to any more is unknown, never shown as a name.
func starterName(starter, launchStart string, cards map[string]room.Card, rows []Member) string {
	id := strings.TrimPrefix(starter, "dhnt:agent/")
	card, live := cards[id]
	if live && launchStart != "" && card.HolderStart != launchStart {
		return "" // a later session took the same id
	}
	for _, r := range rows {
		if id != "" && (r.Session == id || r.Name == id) {
			return r.Name
		}
	}
	if live && card.Member != "" {
		return card.Member
	}
	if id != starter || live || strings.HasPrefix(id, "oneshot-") || strings.HasPrefix(id, "pool-") {
		return ""
	}
	return id
}

// seatHolder names the session or member a seat belongs to. The recorded
// session is exact when it is one of the named member's own. A manager started
// from another member's session holds the seat by its own name; the session
// then says only where it was started.
func seatHolder(cat *fleet.Catalog, rows []Member, name string, inst fleet.Instance) string {
	holder := inst.Label
	if _, known := cat.Agent(holder); !known || !inst.Active() { // a retired label may have a new owner
		holder = inst.Family
	}
	at, known := cat.Agent(holder)
	if at.Ephemeral && at.ClonedFrom != "" { // a pool session's own catalog entry
		if from, ok := cat.Agent(at.ClonedFrom); ok {
			at = from
		}
	}
	for _, r := range rows {
		if r.Session != "" && r.Session == holder {
			if a, ok := cat.Agent(r.Name); ok {
				at, known = a, true
			}
		}
	}
	a, named := cat.Agent(name)
	switch {
	case !named, known && a.Name == at.Name, known && a.IsRetired():
		return holder
	case known && strings.Contains(name, ":") && a.Tool == at.Tool && a.Model == at.Model:
		return holder // several members share one binding; the session tells which
	}
	return a.Name
}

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
			m.display = label(a.Name)
			m.Level, m.Label = m.display.Level, m.display.Text()
			m.Bench = m.Bench || slices.Contains(bench, a.Name)
		}
		return m
	}
	for _, x := range sessions {
		// Pool start identifiers use the resource sampler's own format.
		// Only a proven dead PID disqualifies a persisted lease here.
		if x.PID > 0 && x.StartID != "" && !room.PidAlive(x.PID) {
			continue
		}
		m := row(x.Agent.Name)
		m.Session, m.State = x.ID, "warm"
		if x.Lease != "" {
			m.State = "leased"
			m.Since = x.LeasedAt
			m.Starter = x.Holder
			if x.Request != nil {
				m.LeaseSprint = x.Request.Sprint
				m.Todo = x.Request.TaskTodo
				if m.Todo == "" {
					m.Todo = x.Request.Item
				}
				m.Role, m.Sprint, m.Task = x.Request.Role, x.Request.Sprint, x.Request.Task
				if m.Sprint == 0 {
					m.Sprint = x.Request.TaskSprint
				}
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
	now := time.Now()
	for _, label := range sortedLabels(g) {
		entry := g[label]
		if entry.Holder == "" || label == "owner" {
			continue
		}
		holder := entry.Holder
		stewardLive := false
		if label == "steward" && StewardMember != nil {
			if agent := strings.TrimSpace(StewardMember(now)); agent != "" {
				holder = agent
				stewardLive = true
			}
		} else if entry.instance != "" {
			if inst, err := bus.InstanceStoreFn().Get(entry.instance); err == nil {
				holder = seatHolder(cat, rows, entry.Holder, inst)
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
		if stewardLive && rows[i].State == "idle" {
			rows[i].State = "live"
		}
		if n, ok := strings.CutPrefix(label, "conductor:"); ok && entry.Liveness == role.LivenessLive && rows[i].Sprint == 0 {
			rows[i].Sprint, _ = strconv.ParseInt(n, 10, 64)
		}
	}
	// Match pool sessions by exact ID before considering a named launch.
	cards = PageCards(cards, now)
	byID := map[string]room.Card{}
	for _, c := range cards {
		byID[c.ID] = c
	}
	for _, c := range cards {
		if slices.ContainsFunc(rows, func(m Member) bool { return m.Session == c.ID }) {
			continue
		}
		name := CardMember(c)
		m := row(name)
		i := slices.IndexFunc(rows, func(r Member) bool { return r.Name == m.Name && r.Session == "" })
		if i < 0 {
			if m.ID == "" && !m.Bench && c.Mode != "external" && c.LaunchedBy == "" {
				continue
			}
			rows = append(rows, m)
			i = len(rows) - 1
		}
		rows[i].Session, rows[i].State = c.ID, "live"
	}
	waits := map[string]string{}
	if PendingActivity != nil {
		waits = PendingActivity(now)
	}
	for i := range rows {
		m := &rows[i]
		c := byID[m.Session]
		m.applyActivity(c, waits, now)
		m.Starter = starterName(m.Starter, c.LaunchStart, byID, rows)
		if m.Starter != "" {
			m.Starter = row(m.Starter).Name
		}
		if m.Starter == m.Name {
			m.Starter = ""
		}
	}
	bossCtx := buildBossContext(g, rows, now)
	for i := range rows {
		m := &rows[i]
		if parent := hostParent(*m, bossCtx); parent != "" {
			m.ReportsTo = parent
			continue
		}
		if m.Sprint > 0 {
			manager := fmt.Sprintf("conductor:%d", m.Sprint)
			if slices.Contains(m.Seats, manager) && g != nil {
				m.ReportsTo = g[manager].ReportsTo
				continue
			}
		}
		if m.Working() || m.Sprint > 0 || m.AssignedBoss != "" || m.Starter != "" {
			m.ReportsTo = BossOf(*m, bossCtx).Role
		}
	}
	slices.SortStableFunc(rows, func(a, b Member) int {
		if a.Name != b.Name {
			return strings.Compare(a.Name, b.Name)
		}
		return ActivityRank(a.Activity) - ActivityRank(b.Activity)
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
	if m.Task != "" {
		s += ", " + m.Task
	}
	s += ", " + m.Activity
	if m.Turn.Active(time.Now()) {
		s += ", " + m.Turn.String()
	}
	return s
}
