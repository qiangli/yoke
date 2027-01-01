package team

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/steward"
)

const maxDepth = 6

// BlockingQuestionLine is the one line every discovery surface prints verbatim.
const BlockingQuestionLine = "A blocking question goes to `bashy approve request`, not to the console: it reaches the first link of your chain that can answer."

// ChainInfo is the caller's chain or why no chain could be shown.
type ChainInfo struct {
	Links            []Link   `json:"links,omitempty"`
	Roles            []string `json:"roles,omitempty"`
	Fix              string   `json:"fix,omitempty"`
	Error            string   `json:"error,omitempty"`
	BlockingQuestion string   `json:"blocking_question"`
}

// CallerChain returns the caller's path to the owner (same data as team chain --json).
func CallerChain(from string) ([]Link, error) {
	g, err := loadGraph(time.Now())
	if err != nil {
		return nil, err
	}
	path, _, err := g.callerPath(from, RequestSprint(""), "bashy team chain")
	return path, err
}

// CallerChainInfo never fails: errors are reported in the struct.
func CallerChainInfo(from string) ChainInfo {
	info := ChainInfo{BlockingQuestion: BlockingQuestionLine}
	path, err := CallerChain(from)
	if err != nil {
		info.Error = err.Error()
		var denied *refusal
		if errors.As(err, &denied) {
			info.Fix = denied.fix
			// Extract "(a, b)" role list from cause if present.
			if i := strings.Index(denied.cause, "("); i >= 0 {
				if j := strings.Index(denied.cause[i:], ")"); j >= 0 {
					for _, r := range strings.Split(denied.cause[i+1:i+j], ",") {
						if r = strings.TrimSpace(r); r != "" {
							info.Roles = append(info.Roles, r)
						}
					}
				}
			}
		}
		return info
	}
	info.Links = path
	return info
}

// Link is a role projected with its current seat liveness.
type Link struct {
	Interactive bool   `json:"interactive,omitempty"`
	Previous    string `json:"previous,omitempty"`
	Role
	Liveness role.Liveness `json:"liveness"`
	instance string
	ended    bool
	away     bool // temporary question routing only, never ownership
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
		"assistant": r.assistantLink(now),
		"owner":     storedLink(Role{Label: "owner", Scope: "host", Holder: r.Owner}, now),
	}
	if StewardDecisions != nil {
		entry := g["steward"]
		if d := StewardDecisions(now); d != nil && (entry.Liveness == role.LivenessVacant || entry.heldByAgentNamed(d.Delegate)) {
			entry.Decides = d
		}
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
			Liveness: sprint.Liveness, instance: sprint.HolderInstance, ended: sprint.Ended,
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
	// The kind of actor must match the kind of holder (Sprint 791): only the
	// person holds the owner link, and a person can hold no other link, so a
	// person-kind principal carrying an agent holder's name is not that holder.
	if actor.person != (entry.Label == "owner") {
		return false
	}
	// A session started without a name holds no seat, whatever a record says.
	if !actor.person && fleet.IsUnnamedAgent(actor.name) {
		return false
	}
	if entry.instance != "" {
		return actor.instance != "" && strings.EqualFold(actor.instance, entry.instance)
	}
	return strings.EqualFold(actor.name, entry.Holder)
}

func (g graph) mayManage(actor caller, label string) bool {
	if actor.person || actor.channel != "" || g["steward"].heldBy(actor) {
		return true
	}
	path, _ := g.walk(label, "steward")
	return slices.ContainsFunc(path, func(entry Link) bool {
		return (strings.HasPrefix(entry.Label, "conductor:") || !reserved(entry.Label)) && entry.heldBy(actor)
	})
}

func (g graph) callerRole(actor caller, sprint, command string) (string, error) {
	var matches, unverified []string
	for _, label := range sortedLabels(g) {
		entry := g[label]
		switch {
		case (!actor.person || label == "owner") && entry.matchesCaller(actor):
			matches = append(matches, label)
		case !actor.person && actor.instance == "" && entry.instance != "" && actor.name != "" &&
			strings.EqualFold(entry.Holder, actor.name) && !entry.Liveness.Takeable():
			// The caller's name holds this seat by instance, but this process
			// carries no instance: it is not that holder, and choosing for it
			// would be a guess (Sprint 791).
			unverified = append(unverified, label)
		}
	}
	if len(unverified) > 0 {
		all := append(matches, unverified...)
		return "", refuse(command+" --from "+all[0],
			"the caller holds multiple roles (%s); select one with --from ROLE", strings.Join(all, ", "))
	}
	switch len(matches) {
	case 0:
		if label := conductorRole(sprint); label != "" {
			if _, exists := g[label]; exists {
				return label, nil
			}
		}
		return "steward", nil
	case 1:
		return matches[0], nil
	default:
		return "", refuse(command+" --from "+matches[0],
			"the caller holds multiple roles (%s); select one with --from ROLE", strings.Join(matches, ", "))
	}
}

// heldByAgentNamed reports whether the link's seat is held by the agent a
// delegation names, by instance when the name is an instance address and the
// seat is instance-held, else by name. A person's delegation to agent B never
// lets a different agent seated on the link decide for the person.
func (entry Link) heldByAgentNamed(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || entry.Holder == "" || entry.Liveness == role.LivenessLapsed || entry.Liveness == role.LivenessVacant {
		return false
	}
	if id, ok := bus.ExplicitInstanceID(name); ok {
		return entry.instance != "" && strings.EqualFold(entry.instance, id)
	}
	return strings.EqualFold(entry.Holder, name)
}
