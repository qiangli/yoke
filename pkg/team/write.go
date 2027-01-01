package team

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
)

func (m mutation) apply(r *roster, g graph) (mutation, error) {
	actor := m.actor
	label := m.role.Label
	existing, found := g[label]
	parent, _ := m.flags.GetString("reports-to")
	parent = normalizeLabel(parent)

	switch m.verb {
	case "add":
		if !validLabel(label) || reserved(label) {
			fix := "bashy team add custom-role --reports-to steward"
			return m, refuse(fix, "role label %q is invalid or reserved", label)
		}
		if found {
			return m, refuse("bashy team show", "role %q already exists", label)
		}
		if parent == "" {
			return m, refuse(m.parentFix(g), "a new role requires --reports-to")
		}
		if parent == label {
			return m, refuse(m.parentFix(g), "cycle at %q: a role cannot report to itself", label)
		}
		if _, ok := g[parent]; !ok {
			return m, refuse(m.parentFix(g), "parent role %q does not exist", parent)
		}
		if !g.mayManage(actor, parent) {
			return m, refuse(m.stewardFix(), "%q cannot add below %q, which is outside its reporting subtree", actor.name, parent)
		}
		m.role = Role{
			Label: label, ReportsTo: parent, Scope: g[parent].Scope,
			Decides: &Decisions{Kinds: []string{"info", "decision"}},
		}
		if err := m.edit(); err != nil {
			return m, err
		}
		r.Roles[label] = m.role
	case "set", "rm":
		if reserved(label) {
			return m, refuse("bashy team show", "role %q is a fixed seat", label)
		}
		if !found {
			return m, refuse("bashy team show", "role %q does not exist", label)
		}
		if !g.mayManage(actor, label) {
			return m, refuse(m.stewardFix(), "%q cannot %s %q outside its reporting subtree", actor.name, m.verb, label)
		}
		m.role = existing.Role
		if m.verb == "rm" {
			delete(r.Roles, label)
			for child, entry := range r.Roles {
				if entry.ReportsTo == label {
					entry.ReportsTo = existing.ReportsTo
					r.Roles[child] = entry
				}
			}
			break
		}
		if m.flags.Changed("reports-to") && parent != existing.ReportsTo {
			if _, ok := g[parent]; !ok {
				return m, refuse(m.withParent(existing.ReportsTo), "parent role %q does not exist", parent)
			}
			if !g.mayManage(actor, parent) {
				return m, refuse(m.stewardFix(), "%q cannot move %q under %q outside its reporting subtree", actor.name, label, parent)
			}
			m.role.ReportsTo = parent
		}
		if err := m.edit(); err != nil {
			return m, err
		}
		r.Roles[label] = m.role
	case "assign", "vacate":
		if !found {
			return m, refuse("bashy team show", "role %q does not exist", label)
		}
		if label == "assistant" && m.verb == "vacate" && existing.Interactive && existing.heldBy(actor) {
			r.pop(time.Now(), "release")
			m.role = r.assistantLink(time.Now()).Role
			return m, nil
		}
		if err := m.authorizeHolderChange(g, actor); err != nil {
			return m, err
		}
		m.role = existing.Role
		m.role.Holder = ""
		if m.verb == "assign" {
			to, _ := m.flags.GetString("to")
			holder, err := canonicalHolder(to)
			if err != nil {
				return m, refuse("bashy agent list", "assign %q: %v", label, err)
			}
			if label == "assistant" {
				if err := bus.CheckRoleSession(holder); err != nil {
					return m, err
				}
			}
			m.role.Holder = holder
		}
		switch label {
		case "assistant":
			for len(r.Holds) > 0 {
				r.pop(time.Now(), m.verb)
			}
			m.role.Expires = time.Time{}
			r.Assistant = m.role.Holder
		case "owner":
			r.Owner = m.role.Holder
		default:
			r.Roles[label] = m.role
		}
	}
	return m, nil
}

func (m mutation) authorizeHolderChange(g graph, actor caller) error {
	label := m.role.Label
	switch {
	case label == "owner":
		if !actor.person {
			return refuse("bashy approve request --kind decision --title "+quote("Please run: "+m.withFlag("", "")),
				"the owner seat is managed by the person")
		}
	case label == "steward":
		return refuse("bashy steward "+stewardVerb(m.verb)+" --help", "the steward registry owns this holder")
	case strings.HasPrefix(label, "conductor:"):
		verb := "take"
		if m.verb == "vacate" {
			verb = "stop"
		}
		return refuse("bashy sprint "+verb+" --help", "the sprint board owns the holder of %q", label)
	case strings.HasPrefix(label, "deputy:"):
		verb := "add"
		if m.verb == "vacate" {
			verb = "revoke"
		}
		return refuse("bashy steward deputy "+verb+" --help", "the steward registry owns the holder of %q", label)
	default:
		if !g.mayManage(actor, label) {
			return refuse(m.stewardFix(), "%q cannot %s %q outside its reporting subtree", actor.name, m.verb, label)
		}
	}
	return nil
}

func stewardVerb(verb string) string {
	if verb == "vacate" {
		return "release"
	}
	return "claim"
}

func canonicalHolder(input string) (string, error) {
	name := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(input), "@"))
	if name == "" {
		return "", fmt.Errorf("--to must name an agent or person")
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("holder contains a control character")
	}
	if id, ok := bus.ExplicitInstanceID(name); ok {
		return "instance/" + id, nil
	}
	inst, found, err := bus.ResolveLiveInstanceByLabel(name)
	if err != nil {
		return "", err
	}
	if found {
		return inst.MailAddress(), nil
	}
	if canonical, _, ok := fleet.New().CanonicalPrincipal(name); ok {
		return canonical, nil
	}
	return name, nil
}

func (m mutation) parentFix(g graph) string {
	fix := m.withParent("steward")
	if g.mayManage(m.actor, "steward") {
		return fix
	}
	return askSteward(fix)
}

func validScope(scope string) bool {
	kind, id, _ := strings.Cut(scope, ":")
	switch kind {
	case "sprint":
		n, err := strconv.ParseInt(id, 10, 64)
		return err == nil && n > 0 && id == strconv.FormatInt(n, 10)
	case "task":
		return addressLabel.MatchString(id)
	case "app":
		// A role the owner delegates one app's decisions to (Sprint 824 S7).
		return addressLabel.MatchString(id)
	default:
		return scope == "host"
	}
}

func (m *mutation) edit() error {
	entry := &m.role
	flags := m.flags
	if flags.Changed("scope") {
		raw, _ := flags.GetString("scope")
		scope := normalizeLabel(raw)
		if !validScope(scope) {
			return refuse(m.withFlag("scope", "host"), "invalid scope %q (expected host, sprint:N, task:ID or app:NAME)", raw)
		}
		entry.Scope = scope
	}
	if flags.Changed("budget") {
		budget, _ := flags.GetInt32("budget")
		if budget < 0 {
			return refuse(m.withFlag("budget", "0"), "budget must be non-negative")
		}
		entry.Budget = &budget
	}
	if clear, _ := flags.GetBool("clear-budget"); clear {
		if flags.Changed("budget") {
			return refuse(m.withFlag("clear-budget", "false"), "--budget and --clear-budget cannot be used together")
		}
		entry.Budget = nil
	}
	if flags.Changed("expires") {
		raw, _ := flags.GetString("expires")
		entry.Expires = time.Time{}
		if raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return refuse(m.withFlag("expires", ""), "expiry %q is not an RFC3339 time", raw)
			}
			entry.Expires = t.UTC()
		}
	}
	if flags.Changed("decides") || flags.Changed("allow-risk") {
		policy := Decisions{}
		if entry.Decides != nil {
			policy = *entry.Decides
		}
		if flags.Changed("decides") {
			raw, _ := flags.GetString("decides")
			policy.Kinds = parseList(raw)
		}
		if flags.Changed("allow-risk") {
			raw, _ := flags.GetString("allow-risk")
			policy.AllowRisk = parseList(raw)
		}
		entry.Decides = &policy
	}
	return nil
}

func parseList(raw string) []string {
	out := []string{}
	for _, s := range strings.Split(raw, ",") {
		if tag := normalizeLabel(s); tag != "" {
			out = append(out, tag)
		}
	}
	return out
}
