// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// Badge tells a person who an agent is: its role and what to expect of its
// level. It is computed from the live chain and the agent registry each time
// and never stored. It informs only and grants no right.
type Badge struct {
	Name      string   `json:"name,omitempty"`      // the name to show, without app or level
	About     string   `json:"about,omitempty"`     // display names of app and model, no identifier
	Role      string   `json:"role,omitempty"`      // the mark: assistant, steward, manager or worker
	RoleWord  string   `json:"role_word,omitempty"` // the role in words
	Roles     []string `json:"roles,omitempty"`     // every role in words, when there are several
	Level     int      `json:"level"`               // 0 is not known, never low
	LevelText string   `json:"level_text"`          // L4, or X4 for an agent that calls stronger help
	How       string   `json:"how,omitempty"`       // estimate, measured or with help
	LevelWord string   `json:"level_word"`          // the level in words
	Expect    string   `json:"expect,omitempty"`    // what the agent does well
	Care      string   `json:"care"`                // what the person should watch
	Record    string   `json:"record"`              // how its work was accepted so far
	Note      string   `json:"note,omitempty"`      // a role that does not fit the level
}

const badgeEstimate = "estimate"

// managerLevel is the usual lowest level for a sprint manager. A lower one is
// noted, not refused.
const managerLevel = 4

// badgeRoles are the roles from the highest. A deputy stands in for the
// steward and has its mark.
var badgeRoles = []struct{ kind, role, word string }{
	{"assistant", "assistant", "Personal assistant"},
	{"steward", "steward", "Steward"},
	{"deputy", "steward", "Deputy steward"},
	{"manager", "manager", "Sprint manager"},
	{"worker", "worker", "Worker"},
}

// badgeLevels says the same as the shipped page which-level-does-which-job.
var badgeLevels = [fleet.MaxBand + 1]struct{ word, expect, care string }{
	{"Level not known", "", "Nobody has rated this agent yet. That does not mean it is weak."},
	{"Simple routine", "One small step at a time.", "Do not rely on its judgement."},
	{"Small, clear tasks", "Small tasks with exact instructions.", "Have the result checked."},
	{"Builds", "Good with a clear task.", "After two failures, a higher level takes over."},
	{"Leads and reviews", "Can run a sprint and judge the work of others.", ""},
	{"Top level", "Hard problems, security, advice.", "Slowest and uses the most, so few run."},
}

// BadgeLabel resolves display-safe badge metadata for an agent seat. A
// registered member keeps its registered display name (and its own level only
// while running its own model); any unregistered holder, session, or instance
// identity falls back to the known tool's display name, else "Agent". Raw
// identifiers never enter any field.
func BadgeLabel(cat *fleet.Catalog, labels func(string) fleet.AgentLabel, name, tool, model string, band int) fleet.AgentLabel {
	if cat == nil {
		cat = fleet.New()
	}
	if a, ok := cat.Agent(name); ok {
		if labels == nil {
			labels = fleet.Labels()
		}
		l := labels(a.Name)
		if model != "" && model != a.Model {
			// A-185: its level is the member's only while it runs the member's own model.
			other := fleet.AgentLabel{Nick: l.Nick, Tool: l.Tool, Level: band}
			if other.Tool == "" {
				if t, ok := cat.Tool(tool); ok && t.Display != "" {
					other.Tool = t.Display
				}
			}
			if m, ok := cat.Model(model); ok {
				other.Model = m.Display
				if band == 0 || band == m.Band {
					other.Level, other.Source = m.Band, m.BandSource
				}
			}
			return other
		}
		return l
	}
	l := fleet.AgentLabel{Nick: "Agent", Level: band}
	if t, ok := cat.Tool(tool); ok && t.Display != "" {
		l.Nick = t.Display
	}
	if m, ok := cat.Model(model); ok {
		l.Model = m.Display
		if band == 0 || band == m.Band {
			l.Level, l.Source = m.Band, m.BandSource
		}
	}
	return l
}

// NewBadge describes one agent in the roles it has now. Kinds are the kinds of
// ReportLine; the highest one is the badge's role. A role somebody added by hand
// has no mark of its own, so its holder shows a level only.
func NewBadge(l fleet.AgentLabel, kinds ...string) *Badge {
	b := &Badge{Name: l.Nick, Record: "Accepted the first time: not known yet."}
	b.About = strings.Join(slices.DeleteFunc([]string{l.Tool, l.Model}, func(s string) bool { return s == "" }), " · ")
	for _, r := range badgeRoles {
		if !slices.Contains(kinds, r.kind) {
			continue
		}
		if b.Role == "" {
			b.Role, b.RoleWord = r.role, r.word
		}
		b.Roles = append(b.Roles, r.word)
	}
	if len(b.Roles) < 2 {
		b.Roles = nil
	}
	if l.Level > 0 && l.Level <= fleet.MaxBand {
		b.Level = l.Level
	}
	level := badgeLevels[b.Level]
	b.LevelWord, b.Expect, b.Care = level.word, level.expect, level.care
	switch {
	case b.Level == 0:
		b.LevelText = "–"
	case l.Source == fleet.BandCascade:
		b.LevelText, b.How = fmt.Sprintf("X%d", b.Level), "with help"
		b.Care = "Starts with a smaller model and calls a stronger one when it is stuck. " + b.Care
	case l.Measured():
		b.LevelText, b.How = fmt.Sprintf("L%d", b.Level), "measured"
		b.Care += " The level is measured."
	default:
		b.LevelText, b.How = fmt.Sprintf("L%d", b.Level), badgeEstimate
		b.Care += " The level is an estimate. Not measured yet."
	}
	b.Care = strings.TrimSpace(b.Care)
	if b.Level > 0 && b.Level < managerLevel && slices.Contains(kinds, "manager") {
		b.Note = fmt.Sprintf("Below the usual level for a manager (L%d)", managerLevel)
	}
	return b
}

// HostRoles tells the roles on this computer, assistant, steward and deputy, of
// whoever has one of the given names or instances. It only reads: a display
// never renews or ends a hold on a role.
func HostRoles(now time.Time) func(ids ...string) []string {
	held := map[string][]string{}
	hold := func(kind, holder string) {
		if id := normAgent(strings.TrimPrefix(holder, "instance:")); id != "" {
			held[id] = append(held[id], kind)
		}
	}
	if path, err := storePath(); err == nil {
		if r, err := load(path); err == nil {
			r.refresh(now) // this copy only: a hold that ended shows no longer
			hold("assistant", r.assistantLink(now).Holder)
		}
	}
	hold("steward", RunningSteward())
	_, _, deputies := hostSeats(now)
	for _, d := range deputies {
		if !d.Vacant {
			hold("deputy", d.Holder)
		}
	}
	return func(ids ...string) []string {
		var kinds []string
		for _, id := range ids {
			kinds = append(kinds, held[normAgent(strings.TrimPrefix(id, "instance:"))]...)
		}
		return kinds
	}
}

// As is the same agent seen in one of its roles: the row of a role shows that
// role, and the card still lists all of them.
func (b Badge) As(kind string) *Badge {
	b.Role, b.RoleWord = "", ""
	for _, r := range badgeRoles {
		if r.kind == kind {
			b.Role, b.RoleWord = r.role, r.word
		}
	}
	return &b
}

// Text is the badge in a terminal: [steward]    L4~  [★]. It needs no colour. The
// marks are | || ||| and then [★] [★★], so nobody counts past three.
func (b Badge) Text() string {
	role, level, marks := "", "-", strings.Repeat("|", b.Level)
	if b.Level > 3 {
		marks = "[" + strings.Repeat("★", b.Level-3) + "]"
	}
	if b.Role != "" {
		role = "[" + b.Role + "]"
	}
	if b.Level > 0 {
		level = b.LevelText
		if b.How == badgeEstimate {
			level += "~"
		}
	}
	return fmt.Sprintf("%-11s  %-3s  %-5s", role, level, marks)
}

// kindsOf are the roles the chain gives a member.
func kindsOf(lines []ReportLine, name string) []string {
	var kinds []string
	for _, l := range lines {
		if l.Member == name && name != "" && !slices.Contains(kinds, l.Kind) {
			kinds = append(kinds, l.Kind)
		}
	}
	return kinds
}

// setBadges marks each line of the chain with who holds it.
func setBadges(lines []ReportLine, all []Member) {
	labels := map[string]fleet.AgentLabel{}
	for _, m := range all {
		labels[m.Name] = m.display
	}
	for i := range lines {
		l := &lines[i]
		if l.Kind == "owner" || l.Name == "" {
			continue
		}
		if l.Member == "" {
			// A holder outside the team: its role is known, its level is not.
			l.Badge = NewBadge(fleet.AgentLabel{Nick: l.Name}, l.Kind)
			continue
		}
		label := labels[l.Member]
		label.Nick = cmp.Or(label.Nick, l.Member)
		l.Badge = NewBadge(label, kindsOf(lines, l.Member)...).As(l.Kind)
	}
}

// MemberBadge describes a member by the roles the chain gives it now. A free
// member has a level and no role.
func MemberBadge(m Member, chain []ReportLine) *Badge {
	label := m.display
	label.Nick = cmp.Or(label.Nick, strings.TrimSpace(m.Nick), m.Name)
	return NewBadge(label, kindsOf(chain, m.Name)...)
}

// StewardSession is the session of the member that is the running steward.
func StewardSession(cards []room.Card) (room.Card, bool) {
	name := RunningSteward()
	for _, c := range cards {
		if name != "" && c.Mode == "steward" && (c.Member == name || c.ID == name) {
			return c, true
		}
	}
	return room.Card{}, false
}
