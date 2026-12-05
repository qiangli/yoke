package team

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/steward"
)

const maxDepth = 6

// Link is a role projected with its current seat liveness.
type Link struct {
	Role
	Liveness role.Liveness `json:"liveness"`
	instance string
}

type graph map[string]Link

var hostSeats = steward.HostSeats

func normalizeLabel(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

var addressLabel = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]*$`)

func validLabel(s string) bool {
	_, isInstance := bus.ExplicitInstanceID(s)
	return addressLabel.MatchString(s) && !isInstance
}

func reserved(label string) bool {
	switch label {
	case "owner", "assistant", "steward", "conductor", "deputy":
		return true
	}
	for _, prefix := range []string{"steward:", "conductor:", "deputy:", "instance:", "team.", "steward.", "conductor.", "deputy.", "sprint."} {
		if strings.HasPrefix(label, prefix) {
			return true
		}
	}
	return false
}

func storedLink(entry Role, now time.Time) Link {
	liveness := role.LivenessVacant
	if entry.Holder != "" {
		liveness = role.LivenessUnknown
		if !entry.Expires.IsZero() && !entry.Expires.After(now) {
			liveness = role.LivenessLapsed
		}
	}
	id, _ := bus.ExplicitInstanceID(entry.Holder)
	return Link{Role: entry, Liveness: liveness, instance: id}
}

func spine(now time.Time, r roster) (graph, error) {
	seat, live, deputies := hostSeats(now)
	g := graph{
		"steward": {
			Role:     Role{Label: "steward", ReportsTo: "assistant", Scope: "host", Holder: seat.Holder},
			Liveness: role.Liveness(live), instance: seat.HolderInstance,
		},
		"assistant": storedLink(Role{Label: "assistant", ReportsTo: "owner", Scope: "host", Holder: r.Assistant}, now),
		"owner":     storedLink(Role{Label: "owner", Scope: "host", Holder: r.Owner}, now),
	}
	if StewardDecisions != nil {
		entry := g["steward"]
		entry.Decides = StewardDecisions(now)
		g["steward"] = entry
	}
	for _, deputy := range deputies {
		liveness := role.LivenessVacant
		if !deputy.Vacant {
			liveness = role.LivenessLive
		}
		scope := "host"
		if len(deputy.Scope.Sprints) == 1 {
			scope = fmt.Sprintf("sprint:%d", deputy.Scope.Sprints[0])
		}
		g[normalizeLabel(deputy.Address)] = Link{
			Role:     Role{Label: normalizeLabel(deputy.Address), ReportsTo: "steward", Scope: scope, Holder: deputy.Holder},
			Liveness: liveness, instance: deputy.Holder,
		}
	}
	if role.SprintSeats == nil {
		return g, nil
	}
	sprints, err := role.SprintSeats(now)
	if err != nil {
		return nil, refuse("bashy sprint board", "read conductor seats: %v", err)
	}
	for _, sprint := range sprints {
		label := fmt.Sprintf("conductor:%d", sprint.Number)
		parent := "steward"
		for _, deputy := range deputies {
			if !deputy.Vacant && !strings.EqualFold(deputy.Holder, sprint.HolderInstance) &&
				deputy.Scope.CoversSprint(sprint.Number, sprint.Epic) {
				parent = normalizeLabel(deputy.Address)
				break
			}
		}
		g[label] = Link{
			Role:     Role{Label: label, ReportsTo: parent, Scope: fmt.Sprintf("sprint:%d", sprint.Number), Holder: sprint.Holder},
			Liveness: sprint.Liveness, instance: sprint.HolderInstance,
		}
	}
	return g, nil
}

func (fixed graph) withCustom(r roster, now time.Time) graph {
	g := make(graph, len(fixed)+len(r.Roles))
	for label, entry := range fixed {
		g[label] = entry
	}
	for label, entry := range r.Roles {
		g[label] = storedLink(entry, now)
	}
	return g
}

func (g graph) walk(from, stop string) ([]Link, error) {
	var path []Link
	seen := make(map[string]bool)
	for label := from; label != ""; {
		if seen[label] {
			return path, fmt.Errorf("cycle at %q", label)
		}
		seen[label] = true
		entry, exists := g[label]
		if !exists {
			return path, fmt.Errorf("role %q does not exist", label)
		}
		path = append(path, entry)
		if label == stop {
			return path, nil
		}
		label = entry.ReportsTo
	}
	return path, fmt.Errorf("no path to %s", stop)
}

func sortedLabels[V any](entries map[string]V) []string {
	labels := make([]string, 0, len(entries))
	for label := range entries {
		labels = append(labels, label)
	}
	slices.Sort(labels)
	return labels
}

func (g graph) validate(r roster, change mutation) error {
	for _, label := range sortedLabels(r.Roles) {
		path, err := g.walk(label, "steward")
		if err == nil && len(path)-1 > maxDepth {
			err = fmt.Errorf("depth %d exceeds maximum %d", len(path)-1, maxDepth)
		}
		if err != nil {
			fix := "bashy team set " + label + " --reports-to steward"
			// If this write changed a link on the invalid path, repair that
			// link in the retry. Otherwise repair the invalid role first.
			if (change.verb == "add" || change.verb == "set") &&
				slices.ContainsFunc(path, func(link Link) bool { return link.Label == change.role.Label }) {
				fix = change.withParent("steward")
			}
			if !g.mayManage(change.actor, "steward") {
				fix = askSteward(fix)
			}
			return refuse(fix, "%s: %v", label, err)
		}
	}
	return nil
}

func (entry Link) heldBy(actor caller) bool {
	if entry.Holder == "" || entry.Liveness == role.LivenessLapsed || entry.Liveness == role.LivenessVacant {
		return false
	}
	if entry.instance != "" {
		return actor.instance != "" && strings.EqualFold(actor.instance, entry.instance)
	}
	return strings.EqualFold(actor.name, entry.Holder)
}

func (g graph) mayManage(actor caller, label string) bool {
	if actor.person || g["steward"].heldBy(actor) {
		return true
	}
	path, _ := g.walk(label, "steward")
	return slices.ContainsFunc(path, func(entry Link) bool {
		return (strings.HasPrefix(entry.Label, "conductor:") || !reserved(entry.Label)) && entry.heldBy(actor)
	})
}

func (g graph) callerRole(actor caller) string {
	// A worker with multiple roles starts at its deepest custom link.
	from, depth := "", 0
	for _, label := range sortedLabels(g) {
		entry := g[label]
		if reserved(label) || !entry.heldBy(actor) {
			continue
		}
		if path, err := g.walk(label, "steward"); err == nil && len(path) > depth {
			from, depth = label, len(path)
		}
	}
	if from != "" {
		return from
	}
	for _, label := range []string{"steward", "assistant", "owner"} {
		if g[label].heldBy(actor) {
			return label
		}
	}
	if number, _, ok := strings.Cut(os.Getenv("WEAVE_STORY"), "/"); ok {
		if id, err := strconv.ParseInt(number, 10, 64); err == nil {
			label := fmt.Sprintf("conductor:%d", id)
			if _, ok := g[label]; ok {
				return label
			}
		}
	}
	for _, label := range sortedLabels(g) {
		if reserved(label) && g[label].heldBy(actor) {
			return label
		}
	}
	return "steward"
}
