package team

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
)

// RequestSprint resolves the explicit sprint or the sprint of the calling run.
func RequestSprint(explicit string) string {
	if sprint := strings.TrimSpace(explicit); sprint != "" {
		return sprint
	}
	if sprint := strings.TrimSpace(os.Getenv("BASHY_SPRINT")); sprint != "" {
		return sprint
	}
	if sprint, _, ok := strings.Cut(os.Getenv("WEAVE_STORY"), "/"); ok && conductorRole(sprint) != "" {
		return sprint
	}
	return ""
}

func conductorRole(sprint string) string {
	if number, err := strconv.ParseInt(strings.TrimPrefix(sprint, "#"), 10, 64); err == nil && number > 0 {
		return fmt.Sprintf("conductor:%d", number)
	}
	return ""
}

func (g graph) callerPath(from, sprint, command string) ([]Link, bool, error) {
	actor, _ := currentCaller(false)
	label := normalizeLabel(from)
	specifiesRole := label != ""
	if label == "" {
		var err error
		label, err = g.callerRole(actor, sprint, command)
		if err != nil {
			return nil, false, err
		}
		specifiesRole = g[label].matchesCaller(actor)
	}
	path, err := g.walk(label, "owner")
	if err != nil {
		fix := "bashy team show"
		if entry, exists := g[label]; exists && !reserved(entry.Label) {
			fix = "bashy team set " + label + " --reports-to steward"
		}
		return nil, false, refuse(fix, "%s: %v", label, err)
	}
	return path, specifiesRole, nil
}

// matchesCaller is for discovery. Authorizing a decision still requires the
// instance ID on a seat that was assigned to an instance.
func (entry Link) matchesCaller(actor caller) bool {
	return entry.heldBy(actor) || (actor.instance == "" && actor.name != "" &&
		!entry.Liveness.Takeable() && strings.EqualFold(entry.Holder, actor.name))
}

// RequestScope supplies the approval policy owned by the caller of RouteRequest.
type RequestScope struct {
	Kind       string
	Sprint     string
	Risk       []string
	FinalTags  []string
	Delegate   string
	Delegation *Decisions
	// At, when set, is the first link tried (inclusive); the caller's own
	// roles are not consulted. See ask.NeedSpec.At.
	At string
}

// Hop records one routing decision.
type Hop struct {
	Link string    `json:"link"`
	At   time.Time `json:"at"`
	Why  string    `json:"why"`
}

// RequestRoute is the path stored with an approval.
type RequestRoute struct {
	Chain       []string  `json:"chain"`
	CurrentLink string    `json:"current_link"`
	Holder      string    `json:"holder"`
	Hops        []Hop     `json:"hops"`
	NextClimb   time.Time `json:"next_climb,omitzero"`
}

// RouteRequest starts a held role at its parent and an unseated caller at the
// conductor of its sprint or at steward.
func RouteRequest(from string, scope RequestScope, now time.Time) (RequestRoute, string, error) {
	g, err := requestGraph(scope, now)
	if err != nil {
		return RequestRoute{}, "", err
	}
	if label := conductorRole(scope.Sprint); label != "" {
		if _, exists := g[label]; !exists {
			g[label] = Link{Role: Role{Label: label, ReportsTo: "steward", Scope: conductorRoleScope(scope.Sprint)}, Liveness: role.LivenessVacant}
		}
	}
	var path []Link
	var hasRole bool
	if at := normalizeLabel(scope.At); at != "" {
		if from != "" {
			return RequestRoute{}, "", refuse("bashy approve request --from "+from, "a request starts either from a role or at a link, not both")
		}
		path, err = g.walk(at, "owner")
		if err != nil {
			return RequestRoute{}, "", refuse("bashy team show", "start link %s: %v", at, err)
		}
	} else {
		path, hasRole, err = g.callerPath(from, scope.Sprint, "bashy approve request")
		if err != nil {
			return RequestRoute{}, "", err
		}
	}
	r := RequestRoute{}
	for _, entry := range path {
		r.Chain = append(r.Chain, entry.Label)
		if scope.Sprint == "" {
			if sprint, ok := strings.CutPrefix(entry.Scope, "sprint:"); ok {
				scope.Sprint = sprint
			}
		}
	}
	if hasRole && len(path) > 1 {
		path = path[1:]
	}
	if len(scope.FinalTags) != 0 {
		if index := slices.IndexFunc(path, func(entry Link) bool { return entry.Label == "assistant" }); index >= 0 {
			path = path[index:]
			r.Hops = append(r.Hops, Hop{Link: "assistant", At: now, Why: "tag-to-final"})
		}
	}
	for _, entry := range path {
		why := entry.skipReason(scope, now)
		if why == "" {
			r.CurrentLink, r.Holder = entry.Label, entry.address()
			r.Hops = append(r.Hops, Hop{Link: entry.Label, At: now, Why: "landed"})
			break
		}
		r.Hops = append(r.Hops, Hop{Link: entry.Label, At: now, Why: why})
	}
	return r, scope.Sprint, nil
}

func requestGraph(scope RequestScope, now time.Time) (graph, error) {
	g, err := loadGraph(now)
	if err != nil {
		return nil, err
	}
	steward := g["steward"]
	steward.Decides = scope.Delegation
	// A standalone approval delegation can serve the steward link on hosts
	// that have never seated a steward. A lapsed seat retains its liveness.
	if steward.Liveness == role.LivenessVacant && scope.Delegation != nil && scope.Delegate != "" {
		steward.Holder, steward.Liveness = scope.Delegate, role.LivenessLive
		steward.instance, _ = bus.ExplicitInstanceID(scope.Delegate)
	}
	g["steward"] = steward
	return g, nil
}

func (entry Link) skipReason(scope RequestScope, now time.Time) string {
	if entry.Label == "owner" {
		return ""
	}
	if reason := entry.seatSkip(); reason != "" {
		return reason
	}
	if !entry.covers(scope, now) {
		return "skipped-scope"
	}
	return ""
}

func (entry Link) seatSkip() string {
	switch {
	case entry.Liveness == role.LivenessLapsed:
		return "skipped-lapsed"
	case entry.Holder == "" || entry.Liveness == role.LivenessVacant:
		return "skipped-vacant"
	case entry.Liveness == role.LivenessUnknown && reserved(entry.Label) && entry.Label != "assistant":
		return "skipped-unknown"
	default:
		// Custom and assistant seats are explicit roster assignments. They
		// remain usable until vacated or expired, with no heartbeat store.
		return ""
	}
}

func (entry Link) covers(scope RequestScope, now time.Time) bool {
	if entry.Label == "assistant" {
		return len(scope.FinalTags) == 0 || (scope.Delegation != nil && allows(scope.Delegation.AllowRisk, scope.FinalTags))
	}
	d := entry.Decides
	if strings.HasPrefix(entry.Scope, "sprint:") && entry.Scope != conductorRoleScope(scope.Sprint) {
		return false
	}
	if d == nil && (strings.HasPrefix(entry.Label, "conductor:") || strings.HasPrefix(entry.Label, "deputy:")) {
		return len(scope.Risk) == 0 && (scope.Kind == "info" || scope.Kind == "decision" || scope.Kind == "action")
	}
	if d == nil || (!d.Expires.IsZero() && now.After(d.Expires)) || !slices.Contains(d.Kinds, scope.Kind) ||
		(len(d.Sprints) > 0 && !slices.Contains(d.Sprints, scope.Sprint)) {
		return false
	}
	// The existing delegation covers ordinary tags automatically. Reserved
	// tags never reach the steward, regardless of this scope.
	return entry.Label == "steward" || allows(d.AllowRisk, scope.Risk)
}

func conductorRoleScope(sprint string) string {
	if label := conductorRole(sprint); label != "" {
		return "sprint:" + strings.TrimPrefix(label, "conductor:")
	}
	return ""
}

func allows(allowed, tags []string) bool {
	for _, tag := range tags {
		if !slices.Contains(allowed, tag) {
			return false
		}
	}
	return true
}

func (entry Link) address() string {
	if entry.instance != "" {
		return "instance/" + entry.instance
	}
	return entry.Holder
}

// RequestHolder reads the current occupant of a recorded link and checks
// whether it can still handle the request.
func RequestHolder(label string, scope RequestScope, now time.Time) (string, bool) {
	g, err := requestGraph(scope, now)
	if err != nil {
		return "", false
	}
	entry, ok := g[label]
	return entry.address(), ok && entry.skipReason(scope, now) == ""
}

// RequestDecider identifies the caller if they hold the current link or a
// higher link in the recorded path. The person is authenticated by approvals.
func RequestDecider(r RequestRoute, scope RequestScope, now time.Time) (Link, error) {
	g, err := requestGraph(scope, now)
	if err != nil {
		return Link{}, err
	}
	actor, _ := currentCaller(false)
	current := slices.Index(r.Chain, r.CurrentLink)
	if current < 0 {
		return Link{}, nil
	}
	for _, label := range r.Chain[current:] {
		entry := g[label]
		if label == "owner" || !entry.heldBy(actor) || entry.seatSkip() != "" {
			continue
		}
		if (label == r.CurrentLink || label == "steward" || label == "assistant") && !entry.covers(scope, now) {
			continue
		}
		return entry, nil
	}
	return Link{}, nil
}
