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
	"github.com/qiangli/yoke/pkg/teamrun"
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
	if actor.person != (entry.Label == "owner") { // see heldBy: kinds must match
		return false
	}
	if entry.instance != "" { // an instance-held seat is matched only by that instance
		return entry.heldBy(actor)
	}
	return entry.heldBy(actor) || (actor.instance == "" && actor.name != "" &&
		!entry.Liveness.Takeable() && strings.EqualFold(entry.Holder, actor.name))
}

// RequestScope supplies the approval policy owned by the caller of RouteRequest.
type RequestScope struct {
	Kind       string
	Urgency    string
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
	// Occupants at intake are for display only. Authority follows live seats.
	Occupants   map[string]string `json:"occupants,omitempty"`
	Chain       []string          `json:"chain"`
	CurrentLink string            `json:"current_link"`
	Holder      string            `json:"holder"`
	Hops        []Hop             `json:"hops"`
	NextClimb   time.Time         `json:"next_climb,omitzero"`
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
		if label := normalizeLabel(from); label != "" {
			// --from names a role this process holds; it is not a way to
			// start above a live link the caller does not hold (Sprint 791).
			actor, _ := currentCaller(false)
			if entry, ok := g[label]; !ok || !entry.matchesCaller(actor) {
				return RequestRoute{}, "", refuse("bashy team chain",
					"--from %s: this process does not hold %s; name a role it holds, or omit --from", from, label)
			}
		}
		path, hasRole, err = g.callerPath(from, scope.Sprint, "bashy approve request")
		if err != nil {
			return RequestRoute{}, "", err
		}
		if !hasRole && normalizeLabel(from) == "" {
			if bossPath := g.unseatedBossPath(scope.Sprint, now); len(bossPath) > 0 {
				path = bossPath
			}
		}
	}
	r := RequestRoute{}
	for _, entry := range path {
		r.Chain = append(r.Chain, entry.Label)
		if entry.Label != "owner" && entry.Holder != "" {
			if r.Occupants == nil {
				r.Occupants = make(map[string]string)
			}
			r.Occupants[entry.Label] = entry.Holder
		}
		if scope.Sprint == "" {
			if sprint, ok := strings.CutPrefix(entry.Scope, "sprint:"); ok {
				scope.Sprint = sprint
			}
		}
	}
	labels := r.Chain
	if hasRole && len(labels) > 1 {
		labels = labels[1:]
	}
	if len(scope.FinalTags) != 0 {
		if index := slices.Index(labels, "assistant"); index >= 0 {
			labels = labels[index:]
			r.Hops = append(r.Hops, Hop{Link: "assistant", At: now, Why: "tag-to-final"})
		}
	}
	if err := r.land(g, labels, scope, now, "landed"); err != nil {
		return RequestRoute{}, "", err
	}
	return r, scope.Sprint, nil
}

// HopTimeoutHelp documents the per-urgency environment overrides.
const HopTimeoutHelp = "Hop deadlines default to 15m urgent, 2h normal and 8h low. " +
	"Set BASHY_APPROVE_HOP_URGENT, BASHY_APPROVE_HOP_NORMAL or BASHY_APPROVE_HOP_LOW to a positive duration (for example, 30m)."

func hopTimeout(urgency string) (time.Duration, error) {
	key, fallback := "BASHY_APPROVE_HOP_NORMAL", 2*time.Hour
	switch urgency {
	case "urgent":
		key, fallback = "BASHY_APPROVE_HOP_URGENT", 15*time.Minute
	case "low":
		key, fallback = "BASHY_APPROVE_HOP_LOW", 8*time.Hour
	}
	if value := os.Getenv(key); value != "" {
		d, err := time.ParseDuration(value)
		if err != nil || d <= 0 {
			return 0, fmt.Errorf("approve: %s must be a positive duration — unset %s or set it to %s", key, key, fallback)
		}
		return d, nil
	}
	return fallback, nil
}

func (r *RequestRoute) land(g graph, labels []string, scope RequestScope, now time.Time, reason string) error {
	var skipped []Hop
	for _, label := range labels {
		entry, exists := g[label]
		if !exists {
			entry = Link{Role: Role{Label: label}, Liveness: role.LivenessVacant}
		}
		if why := entry.skipReason(scope, now); why != "" {
			skipped = append(skipped, Hop{Link: label, At: now, Why: why})
			continue
		}
		var deadline time.Time
		if label != "owner" {
			timeout, err := hopTimeout(scope.Urgency)
			if err != nil {
				return err
			}
			deadline = now.Add(timeout)
		}
		r.CurrentLink, r.Holder, r.NextClimb = label, entry.address(), deadline
		r.Hops = append(r.Hops, skipped...)
		r.Hops = append(r.Hops, Hop{Link: label, At: now, Why: reason})
		return nil
	}
	return nil
}

// ClimbRequest moves a due route to the next eligible link in its recorded
// chain. The caller holds the approvals lock and persists the updated route.
// created is the fallback for older requests without a recorded landing time.
func ClimbRequest(r *RequestRoute, scope RequestScope, created, now time.Time) (bool, error) {
	current := slices.Index(r.Chain, r.CurrentLink)
	if current < 0 || current == len(r.Chain)-1 || r.CurrentLink == "owner" {
		return false, nil
	}
	deadline := r.NextClimb
	if deadline.IsZero() {
		// K2 recorded the landing in the hop log before it set deadlines.
		if len(r.Hops) > 0 && !r.Hops[len(r.Hops)-1].At.IsZero() {
			created = r.Hops[len(r.Hops)-1].At
		}
		timeout, err := hopTimeout(scope.Urgency)
		if err != nil {
			return false, err
		}
		deadline = created.Add(timeout)
	}
	g, err := requestGraph(scope, now)
	if err != nil {
		return false, err
	}
	previous := r.CurrentLink
	reason := "climbed-timeout"
	if now.Before(deadline) {
		l := g[previous]
		if !l.away && !((previous == "steward" || previous == "assistant") && (l.Liveness == role.LivenessVacant || l.Liveness == role.LivenessLapsed)) {
			return false, nil
		}
		reason = "climbed-away"
	}
	if err := r.land(g, r.Chain[current+1:], scope, now, reason); err != nil {
		return false, err
	}
	return previous != r.CurrentLink, nil
}

func requestGraph(scope RequestScope, now time.Time) (graph, error) {
	g, err := loadGraph(now)
	if err != nil {
		return nil, err
	}
	steward := g["steward"]
	// The person's delegation is the steward link's decides scope only while
	// the agent it names holds that link; on a vacant seat that agent fills
	// it. Any other agent seated there decides nothing delegated (Sprint 791).
	steward.Decides = nil
	switch {
	case scope.Delegation == nil || scope.Delegate == "":
	case steward.Liveness == role.LivenessVacant:
		steward.Decides = scope.Delegation
		steward.Holder, steward.Liveness = scope.Delegate, role.LivenessLive
		steward.instance, _ = bus.ExplicitInstanceID(scope.Delegate)
	case steward.heldByAgentNamed(scope.Delegate):
		steward.Decides = scope.Delegation
	}
	g["steward"] = steward
	st, e := teamrun.Load()
	if e != nil {
		return nil, e
	}
	if st.State == teamrun.Running {
		// Without a stop, a lost session or an absence timer there is
		// nothing for a live card to override. An ordinary timeout must
		// still save its route when the room is unavailable for delivery.
		checkOpen := len(st.Away) > 0 || len(st.Back()) > 0 || st.Named != nil && len(st.Named.Back()) > 0
		present, e := readPresence(now, checkOpen)
		if e != nil {
			return nil, e
		}
		for _, label := range []string{"steward", "assistant"} {
			entry := g[label]
			// Keep the existing reason for a vacant or expired office.
			entry.away = entry.seatSkip() == "" && present.officerAway(st, entry)
			g[label] = entry
		}
		for id, a := range st.Away {
			label := fmt.Sprintf("conductor:%d", id)
			entry, ok := g[label]
			if ok && !entry.ended && entry.Holder == a.Holder && entry.instance == a.Instance && a.Elapsed >= managerGrace && present.absent(st, entry.Liveness, a.Holder) {
				entry.away = true
				g[label] = entry
			}
		}
	}
	return g, nil
}

func (entry Link) skipReason(scope RequestScope, now time.Time) string {
	if entry.Label == "owner" {
		return ""
	}
	if entry.away {
		return "skipped-away"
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
		// A person-only tag is the assistant's only under the person's
		// allowance, and only while the agent that delegation names holds
		// the assistant seat (Sprint 791).
		return len(scope.FinalTags) == 0 || (scope.Delegation != nil && entry.heldByAgentNamed(scope.Delegate) &&
			allows(scope.Delegation.AllowRisk, scope.FinalTags))
	}
	d := entry.Decides
	if strings.HasPrefix(entry.Scope, "sprint:") && entry.Scope != conductorRoleScope(scope.Sprint) {
		return false
	}
	if d == nil && (strings.HasPrefix(entry.Label, "conductor:") || strings.HasPrefix(entry.Label, "deputy:") || strings.HasPrefix(entry.Label, "member:")) {
		return len(scope.Risk) == 0 && len(scope.FinalTags) == 0 && (scope.Kind == "info" || scope.Kind == "decision" || scope.Kind == "action")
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
	g.ensureMemberLink(label, now)
	entry, ok := g[label]
	return entry.address(), ok && entry.skipReason(scope, now) == ""
}

// HoldsSeat reports whether the caller holds the seat named label in the
// request's graph, whatever the request's tags: it answers who the seat
// holder is, and what that holder may decide is the caller's to check (a
// risk-tagged request is skipped by the assistant link, yet its seated
// assistant may still record the person's deny). A lapsed or vacant seat is
// held by no one.
func HoldsSeat(label string, scope RequestScope, now time.Time) (bool, error) {
	g, err := requestGraph(scope, now)
	if err != nil {
		return false, err
	}
	g.ensureMemberLink(label, now)
	actor, _ := currentCaller(false)
	entry, ok := g[label]
	return ok && entry.heldBy(actor) && entry.seatSkip() == "", nil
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
		g.ensureMemberLink(label, now)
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

// unseatedBossPath uses the single BossOf resolver to pick the starting link
// for an unseated agent caller: sprint manager -> assigned boss -> running
// starter (its role or a synthetic member link) -> steward -> assistant -> owner.
func (g graph) unseatedBossPath(sprint string, now time.Time) []Link {
	actor, _ := currentCaller(false)
	if actor.person || (actor.name == "" && actor.instance == "") {
		return nil
	}
	rows, err := members(g)
	if err != nil || len(rows) == 0 {
		return nil
	}
	var callerMember Member
	found := false
	for _, row := range rows {
		if sameAgent(row.Name, actor.name) || (row.Session != "" && sameAgent(row.Session, actor.name)) ||
			(actor.instance != "" && sameAgent(row.Session, actor.instance)) {
			if !found || !callerMember.Working() && row.Working() {
				callerMember, found = row, true
			}
		}
	}
	if !found {
		return nil
	}
	if n, err := strconv.ParseInt(strings.TrimPrefix(strings.TrimSpace(sprint), "#"), 10, 64); err == nil && n > 0 {
		callerMember.Sprint = n
	}
	bossCtx := buildBossContext(g, rows, now)
	boss := BossOf(callerMember, bossCtx)
	switch boss.Kind {
	case "manager":
		if _, exists := g[boss.Role]; !exists {
			g[boss.Role] = Link{Role: Role{Label: boss.Role, ReportsTo: "steward", Scope: "sprint:" + strings.TrimPrefix(boss.Role, "conductor:")}, Liveness: role.LivenessVacant}
		}
		if path, err := g.walk(boss.Role, "owner"); err == nil {
			return path
		}
	case "starter", "assigned":
		if _, exists := g[boss.Role]; exists {
			if path, err := g.walk(boss.Role, "owner"); err == nil {
				return path
			}
		}
		if strings.HasPrefix(boss.Role, "member:") && boss.Member != "" {
			g.addMemberChain(boss.Member, bossCtx, map[string]bool{})
			if path, err := g.walk(boss.Role, "owner"); err == nil {
				return path
			}
		}
	}
	return nil
}

func (g graph) addMemberChain(memberName string, ctx BossContext, seen map[string]bool) string {
	k := normAgent(memberName)
	if k == "" || seen[k] {
		return "steward"
	}
	seen[k] = true
	label := "member:" + memberName
	parent := "steward"
	if m, ok := ctx.Members[memberName]; ok {
		upper := BossOf(m, ctx)
		switch {
		case upper.Kind == "starter" && strings.HasPrefix(upper.Role, "member:") && upper.Member != "":
			parent = g.addMemberChain(upper.Member, ctx, seen)
		case upper.Role != "" && upper.Role != "owner":
			if _, exists := g[upper.Role]; exists {
				parent = upper.Role
			}
		}
	}
	g[label] = Link{
		Role:     Role{Label: label, ReportsTo: parent, Scope: "host", Holder: memberName},
		Liveness: role.LivenessLive,
	}
	return label
}

func (g graph) ensureMemberLink(label string, now time.Time) {
	name, ok := strings.CutPrefix(label, "member:")
	if !ok || name == "" {
		return
	}
	if _, exists := g[label]; exists {
		return
	}
	rows, err := members(g)
	if err != nil {
		return
	}
	for _, row := range rows {
		if sameAgent(row.Name, name) && row.Working() {
			g[label] = Link{
				Role:     Role{Label: label, ReportsTo: "steward", Scope: "host", Holder: row.Name},
				Liveness: role.LivenessLive,
			}
			return
		}
	}
}
