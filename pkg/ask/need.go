package ask

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/qiangli/yoke/pkg/team"
)

func init() {
	bus.BeforeInboxRead = ClimbPending
	steward.AfterHeartbeat = ClimbPending
	team.StewardDecisions = func(now time.Time) *team.Decisions {
		delegation, ok := ActiveDelegation(now)
		if !ok {
			return nil
		}
		return delegation.decisions()
	}
}

func (d Delegation) decisions() *team.Decisions {
	kinds := d.Kinds
	if len(kinds) == 0 {
		kinds = NeedKinds
	}
	return &team.Decisions{
		Kinds: kinds, Sprints: d.Sprints, AllowRisk: d.AllowRisk, Expires: d.Expires, Delegate: d.To,
	}
}

// SourceNeeds marks an approval raised as a typed "needs you" request: a
// question an agent or sprint manager puts to its human (Sprint 745). It shares
// the approval queue, id space and decision record with every other approval;
// what it adds is a kind, options, a recommendation, refs, a deadline, risk tags
// and a route through the chain of command.
const SourceNeeds = "needs"

// Need kinds.
const (
	NeedDecision = "decision"
	NeedApproval = "approval"
	NeedAction   = "action"
	NeedInfo     = "info"
	// NeedTriage is a routing tag, not a new seat type: the first role in
	// the chain whose decides lists it takes the request (Sprint 812).
	NeedTriage = "triage"
)

// NeedKinds is the closed set of kinds.
var NeedKinds = []string{NeedDecision, NeedApproval, NeedAction, NeedInfo, NeedTriage, NeedUpgrade, NeedInstall, NeedBuild}

// Urgency levels.
var NeedUrgencies = []string{"low", "normal", "urgent"}

// NonDelegable is the default set of risk tags only the human answers. The
// human may widen a delegation to cover some of them (Delegation.AllowRisk);
// nobody else can.
var NonDelegable = []string{"deploy", "security", "credentials", "money", "delete", "access"}

// Routes.
const (
	RouteDelegate = "delegate"
	RouteHuman    = "human"
	// RouteChain is no longer stored: a chain-routed request is one with a
	// RequestRoute, and Route keeps its original meaning (see syncLegacyRoute).
	RouteChain = "chain"
)

// ViaDelegate and ViaAgent mark decisions made by agents on the person's
// behalf. ViaBoard marks a decision made on the sprint board web UI.
const (
	ViaDelegate = "delegate"
	// ViaInstruction marks an agent's answer made on the person's explicit
	// instruction (approve --on-instruction), without a standing delegation.
	ViaInstruction = "instruction"
	ViaAgent       = "agent"
	ViaBoard       = "board"
)

// NeedTTL is how long a needs request waits. It is a question put to a person,
// not a resume token, so it outlives a day; NeedRetention keeps a decided one
// listed (the on-behalf audit) long after the requester continued.
const (
	NeedTTL       = 30 * 24 * time.Hour
	NeedRetention = 30 * 24 * time.Hour
	// ReportTTL is how long a silent report (a need with nothing for a person
	// to decide) waits before it reaps itself, so the queue does not fill with
	// error reports nobody triaged (todo 8b2f9be8755f). A report is normally
	// retired the moment its backing todo is triaged; this is the backstop.
	ReportTTL = 7 * 24 * time.Hour
)

// Need is the typed body of a needs request.
type Need struct {
	TodoDir string `json:"todo_dir,omitempty"` // local list selected at intake
	// CheckQuestion applies the structured question check at owner handoff.
	CheckQuestion bool `json:"check_question,omitempty"`
	// Default is the offered option proposed if the person gives no preference.
	// It does not decide the request on timeout.
	Default string `json:"default,omitempty"`
	// Precedent cites the source of Recommend when a risky request needs the owner.
	Precedent string    `json:"precedent,omitempty"`
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Question  string    `json:"question,omitempty"` // sanitized text when the prompt frame clipped the title
	Recommend string    `json:"recommend,omitempty"`
	Refs      []string  `json:"refs,omitempty"`
	Deadline  time.Time `json:"deadline,omitzero"`
	Urgency   string    `json:"urgency"`
	Risk      []string  `json:"risk,omitempty"`
	Key       string    `json:"key,omitempty"`
	Human     string    `json:"human"`
	From      string    `json:"from,omitempty"`
	Route     string    `json:"route"`
	Delegate  string    `json:"delegate,omitempty"`

	// Labels and Fields are what the requester declares for owner-rule
	// matching (Sprint 812); App names whose per-app rules apply, Tier the
	// triage tier that raised it. All generic: no app or domain vocabulary.
	Labels []string     `json:"labels,omitempty"`
	Fields []FieldValue `json:"fields,omitempty"`
	App    string       `json:"app,omitempty"`
	Tier   string       `json:"tier,omitempty"`

	OwnerNoticePending bool `json:"owner_notice_pending,omitempty"`
	*team.RequestRoute
}

// NeedSpec is what a caller supplies to raise a needs request.
type NeedSpec struct {
	todoDir string
	// CheckQuestion opts into requiring options, recommendation and default at owner handoff.
	CheckQuestion bool
	// Default names an offered option, without changing timeout behavior.
	Default   string
	Kind      string
	Title     string
	Options   []ApprovalOption
	Recommend string
	Refs      []string
	Deadline  time.Time
	Urgency   string
	Risk      []string
	Key       string
	Sprint    string
	// TTL shortens how long the request waits; zero means NeedTTL.
	TTL      time.Duration
	FromRole string
	// At starts the walk AT this link (inclusive) instead of the caller's
	// chain: for requests raised on behalf of something else, such as the
	// reaper raising for a stalled run, whose parent link is known and must
	// not depend on whoever ran the sweep. Exclusive with FromRole.
	At string
	// Labels, Fields, App and Tier feed owner-rule matching (Sprint 812).
	Labels []string
	Fields []FieldValue
	App    string
	Tier   string
}

// IsNeed reports whether this approval is a typed needs request.
func (r Request) IsNeed() bool {
	return r.IsApproval() && r.Approval != nil && r.Approval.Need != nil
}

// detectAgentTool is fleet.DetectTool, a seam so tests run as a human even
// under an agent harness.
var detectAgentTool = fleet.DetectTool

// callerAgent names the agent this process runs as, or "" for a human at a
// shell. An agent is a session that declared BASHY_AGENT or runs under an agent
// harness the fleet recognises.
func callerAgent() string {
	c := principal.ResolveCallerWith(detectAgentTool)
	if c.Agent != "" {
		return c.Agent
	}
	if c.Instance != "" {
		return "instance/" + c.Instance
	}
	return ""
}

// requesterName is the name an answer to this caller's request must reach.
// A stamped agent or pool seat keeps its own name. An attended vendor session
// that the front door names only by its tool (or could not attribute) is
// recorded by its registered session name: the nearest live interactive room
// card above this process, the row `bashy chat sessions` lists as the session
// (request a19935e8 recorded "codex" for session codex-048a683b).
func requesterName() string {
	name := callerAgent()
	if name == "" || !namedOnlyByHarness(name) {
		return name
	}
	if session := ownSessionName(); session != "" {
		return session
	}
	return name
}

// namedOnlyByHarness reports whether name is the harness's tool name or the
// front door's "unattributed", rather than a name the session was stamped with.
func namedOnlyByHarness(name string) bool {
	if name == "unattributed" {
		return true
	}
	if strings.HasPrefix(name, "instance/") {
		return false
	}
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT"} {
		if strings.EqualFold(strings.TrimSpace(os.Getenv(key)), name) {
			return false
		}
	}
	if s, ok := bus.CurrentSpeaker(); ok && s.Channel != "" && strings.EqualFold(s.Channel, name) {
		return true
	}
	tool, ok := detectAgentTool()
	return ok && strings.EqualFold(tool, name)
}

// ownSessionName finds the registered name of the interactive session this
// process runs in: the nearest ancestor holding a live interactive room card.
// The session's log-only instance and shell rows (ids with a colon or slash)
// are not names an answer reaches. A seam for tests.
var ownSessionName = func() string {
	cards, err := room.PeekMembers()
	if err != nil || len(cards) == 0 {
		return ""
	}
	found := ""
	bus.NearestAncestor(func(pid int) bool {
		for _, c := range cards {
			if c.Mode != "interactive" || strings.ContainsAny(c.ID, ":/") {
				continue
			}
			if c.PID == pid || c.OwnerPID == pid {
				found = c.ID
				return true
			}
		}
		return false
	})
	return found
}

// A launch stamp may name an agent. A request is still for the person
// represented by the stamp, or for the local account when it has no owner.
func needHuman() string {
	if kind, name, owner, err := principal.ParseURN(os.Getenv("BASHY_PRINCIPAL")); err == nil {
		if kind == principal.KindPerson {
			return name
		}
		if owner != principal.LocalOwner {
			return owner
		}
		return firstNonEmpty(os.Getenv("USER"), os.Getenv("LOGNAME"), "unknown")
	}
	return principalName()
}

// RaiseNeed routes a needs request through the chain of command. Raising again
// with the same key while the first is undecided returns the first.
func RaiseNeed(spec NeedSpec) (Request, error) {
	return raiseNeed(spec, time.Now())
}

func raiseNeed(spec NeedSpec, now time.Time) (Request, error) {
	if !slices.Contains(NeedKinds, spec.Kind) {
		return Request{}, fmt.Errorf("approve: --kind must be one of %s, got %q", strings.Join(NeedKinds, ", "), spec.Kind)
	}
	if strings.TrimSpace(spec.Title) == "" {
		return Request{}, errors.New("approve: a request needs --title")
	}
	if spec.Urgency == "" {
		spec.Urgency = "normal"
	}
	if !slices.Contains(NeedUrgencies, spec.Urgency) {
		return Request{}, fmt.Errorf("approve: --urgency must be one of %s, got %q", strings.Join(NeedUrgencies, ", "), spec.Urgency)
	}
	if spec.Recommend != "" && !hasOption(spec.Options, spec.Recommend) {
		return Request{}, fmt.Errorf("approve: --recommend %q is not one of the options", spec.Recommend)
	}
	spec.Risk = normTags(spec.Risk)
	for _, r := range spec.Risk {
		if r == "" {
			return Request{}, errors.New("approve: empty --risk tag")
		}
	}
	spec.Labels = normTags(spec.Labels)
	for _, l := range spec.Labels {
		if l == "" {
			return Request{}, errors.New("approve: empty --label — drop the empty label or name what the request is about")
		}
	}
	seenField := map[string]bool{}
	for _, f := range spec.Fields {
		if strings.TrimSpace(f.Name) == "" {
			return Request{}, errors.New("approve: a --field needs a name — write it as field=value:unit")
		}
		if seenField[strings.ToLower(f.Name)] {
			return Request{}, fmt.Errorf("approve: --field %q is declared twice — declare each field once", f.Name)
		}
		seenField[strings.ToLower(f.Name)] = true
	}
	if spec.App != "" && !validAppName(spec.App) {
		return Request{}, fmt.Errorf("approve: --app %q is not a plain name — name the app as one path component", spec.App)
	}
	key := spec.Key
	if key == "" {
		key = spec.Kind + "\x00" + spec.Title
	}
	sprint := team.RequestSprint(spec.Sprint)
	need := &Need{
		TodoDir: spec.todoDir,
		Kind:    spec.Kind, Title: sanitizePrompt(spec.Title), Recommend: spec.Recommend,
		CheckQuestion: spec.CheckQuestion || spec.Default != "", Default: spec.Default,
		Refs: append([]string(nil), spec.Refs...), Deadline: spec.Deadline,
		Urgency: spec.Urgency, Risk: spec.Risk,
		Labels: append([]string(nil), spec.Labels...),
		Fields: append([]FieldValue(nil), spec.Fields...),
		App:    strings.TrimSpace(spec.App), Tier: strings.ToLower(strings.TrimSpace(spec.Tier)),
		Key: key, Human: needHuman(), From: requesterName(),
	}
	if question := sanitizeText(spec.Title); question != need.Title {
		need.Question = question
	}
	scope := need.requestScope(sprint, now)
	scope.At = spec.At
	route, sprint, err := team.RouteRequest(spec.FromRole, scope, now)
	if err != nil {
		return Request{}, err
	}
	if existing, ok := findPendingNeed(key); ok {
		return existing, nil
	}
	// A report has nothing for a person to decide: it is raised silently, so
	// no owner notice is pending even when the chain has no live seat and the
	// request lands on the owner link. notifyChainHolder and dueForClimb read
	// the same predicate, so it is never messaged or climbed (todo
	// 8b2f9be8755f). A real question keeps the owner handoff.
	report := reportNeedsNoDecision(need, spec.Options)
	if !report && route.CurrentLink == "owner" {
		route.Holder = need.Human
		need.OwnerNoticePending = true
	}
	need.RequestRoute = &route
	need.syncLegacyRoute()
	ttl := NeedTTL
	if report {
		ttl = ReportTTL
	} else if spec.TTL > 0 {
		ttl = spec.TTL
	}
	return raiseApproval(ApprovalSpec{
		Source: SourceNeeds, Argv: []string{"needs", spec.Kind, need.Title},
		Sprint: sprint, Options: spec.Options, TTL: ttl,
		Prompt: need.Title, Token: PlanToken([]string{key}), need: need,
	}, now)
}

func (n *Need) requestScope(sprint string, now time.Time) team.RequestScope {
	scope := team.RequestScope{Kind: n.Kind, Urgency: n.Urgency, Sprint: sprint, Risk: n.Risk}
	for _, tag := range n.Risk {
		if slices.Contains(NonDelegable, tag) {
			scope.FinalTags = append(scope.FinalTags, tag)
		}
	}
	if d, ok := ActiveDelegation(now); ok && sameHuman(d.Human, n.Human) {
		scope.Delegate, scope.Delegation = d.To, d.decisions()
	}
	return scope
}

func (n *Need) stewardDeadlinePassed(now time.Time) bool {
	return n.CurrentLink == "steward" && !n.Deadline.IsZero() && now.After(n.Deadline)
}

// normTags lower-cases and trims risk tags, so "Deploy" and " deploy" are the
// non-delegable "deploy".
func normTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, strings.ToLower(strings.TrimSpace(t)))
	}
	return out
}

func hasOption(opts []ApprovalOption, id string) bool {
	for _, o := range opts {
		if o.ID == id {
			return true
		}
	}
	return false
}

func findPendingNeed(key string) (Request, bool) {
	all, err := ListApprovals()
	if err != nil {
		return Request{}, false
	}
	for _, r := range all {
		if !r.IsNeed() || r.Approval.Need.Key != key {
			continue
		}
		if _, decided := LoadDecision(r.ID); !decided {
			return r, true
		}
	}
	return Request{}, false
}

// NeedState describes who has a pending request or who answered it.
func NeedState(r Request, now time.Time) string {
	if d, ok := LoadDecision(r.ID); ok {
		return answeredNeedState(d)
	}
	n := r.Approval.Need
	_, heldAt := n.requestHolder(r.Approval.Sprint, now)
	return n.pendingState(heldAt, now)
}

func answeredNeedState(d Decision) string {
	switch d.Via {
	case ViaDelegate:
		return "answered-by-delegate"
	case ViaAgent:
		return "answered-by-agent"
	case ViaPrecedent:
		return "answered-by-precedent"
	case viaQuestionRefused:
		return "question-refused"
	default:
		return "answered-by-human"
	}
}

func (n *Need) pendingState(heldAt string, now time.Time) string {
	switch heldAt {
	case "steward":
		return "delegated"
	case "owner":
		if (n.RequestRoute == nil && n.Route == RouteDelegate) || (n.RequestRoute != nil && n.CurrentLink != "owner") {
			return "escalated"
		}
		if !n.Deadline.IsZero() && now.After(n.Deadline) {
			return "overdue"
		}
		return "open"
	default:
		return "assigned"
	}
}

// NeedsHuman reports whether an undecided needs request is waiting on the human
// (open, overdue or escalated), which is what the board alerts on. A report
// that needs no decision is never listed, counted or put to a person: it stays
// a silent item an agent triages from the feedback list (todo 8b2f9be8755f).
func NeedsHuman(r Request, now time.Time) bool {
	if !r.IsNeed() || r.ClearableReport() {
		return false
	}
	switch NeedState(r, now) {
	case "open", "overdue", "escalated":
		return true
	}
	return false
}

// PendingNeeds returns undecided needs requests, oldest first.
func PendingNeeds() ([]Request, error) {
	all, err := PendingApprovals()
	if err != nil {
		return nil, err
	}
	var out []Request
	for _, r := range all {
		if r.IsNeed() {
			out = append(out, r)
		}
	}
	return out, nil
}

// ErrNotYours refuses a decision by someone outside the request's authority.
var ErrNotYours = errors.New("approve: only the human this request is for, or their delegate inside its scope, may answer it")

// CanDecideNeed checks whether the current caller may answer r without
// recording a decision. Directors use it before spending a model call: an
// unseated process or an agent below the request is refused by the same K2 rule
// as Decide, rather than asking a model and failing only afterwards.
// A pass of bashy's own names itself.
func CanDecideNeed(r Request, duty ...string) error {
	if !r.IsNeed() {
		return errors.New("approve: only a typed needs request can be answered by the director")
	}
	var c Caller
	if len(duty) > 0 {
		c.Duty = duty[0]
	}
	return checkNeedDecider(r, &Decision{}, DecideOpts{Caller: c})
}

// CheckHumanDecider reports whether the authenticated person human may answer
// r: the check Decide makes for Caller.Human, without recording anything. A
// front end uses it to offer only what that person can answer.
func CheckHumanDecider(r Request, human string) error {
	if !r.IsNeed() || human == "" {
		return ErrNotYours
	}
	return checkNeedDecider(r, &Decision{}, DecideOpts{Caller: Caller{Human: human}})
}

// Caller says who decides. Human is set by a front end that authenticated a
// person (the board). With none of these set, the calling process decides: an
// agent answers as that agent, anyone else has to be the person at a terminal
// (provePerson).
type Caller struct {
	Human string
	// Channel names a way that checked the person itself before it called,
	// without naming them here: a paired chat, an editor's dialog, a remote
	// answer. It lifts the terminal proof and nothing else.
	Channel string
	// Duty names a pass of bashy's own (a timeout, the triage pass). It
	// decides under that name, never as the person.
	Duty string
}

// checkNeedDecider authorizes the person or a permitted agent and records
// who the agent acted for.
func checkNeedDecider(r Request, d *Decision, opt DecideOpts) error {
	n := r.Approval.Need
	d.Person = nil
	if d.OptionID != "" && !hasOption(r.Approval.Options, d.OptionID) {
		return fmt.Errorf("approve: option %q is not one of this request's options", d.OptionID)
	}
	if opt.Caller.Human != "" {
		if !sameHuman(opt.Caller.Human, n.Human) {
			return ErrNotYours
		}
		if d.By == "" { // keep a channel's own record of who answered (remote seat)
			d.By = opt.Caller.Human
		}
		d.Person = personAnswer(opt.Caller.Human, opt)
		return nil
	}
	agent := callerAgent()
	if agent == "" && opt.Caller.Duty != "" {
		// A timeout only ever refuses; any other pass answers triage alone.
		if refuses := opt.Caller.Duty == DutyTimeout && d.Verdict == VerdictDeny; !refuses && n.Kind != NeedTriage {
			return fmt.Errorf("%w (%s, a pass of bashy's own, does not answer this kind)", ErrNotYours, opt.Caller.Duty)
		}
		d.By, d.OnBehalfOf = opt.Caller.Duty, n.Human
		return nil
	}
	if agent == "" {
		if !sameHuman(needHuman(), n.Human) {
			return ErrNotYours
		}
		if opt.Caller.Channel == "" {
			if err := provePerson(); err != nil {
				return fmt.Errorf("%w: %w", ErrNotYours, err)
			}
		}
		d.By = needHuman()
		d.Person = personAnswer(d.By, opt)
		return nil
	}
	if _, ok := r.TerminalQuestion(); ok {
		// The answer goes straight back to the agent that asked, as the
		// person's own word. No agent gives it, not even a no on instruction.
		return fmt.Errorf("%w (this is an agent's own permission question; only %s answers it, yes or no, in Needs you or in that agent's terminal)", ErrNotYours, n.Human)
	}
	if instr := strings.TrimSpace(opt.Instruction); instr != "" {
		// Only the agent holding the person's assistant seat records a
		// decision on the person's words, and never on a request it raised
		// itself (story 84c9cc33; the approvals kb: the assistant answers by
		// role, no agent seats itself, no agent decides its own request).
		if n.From != "" && strings.EqualFold(strings.TrimSpace(n.From), agent) {
			return fmt.Errorf("%w (%s raised this request, and an agent never decides its own request, even on instruction) — %s or the agent holding %s's assistant seat answers it (see bashy team show)",
				ErrNotYours, agent, n.Human, n.Human)
		}
		seated, err := team.HoldsSeat("assistant", n.requestScope(r.Approval.Sprint, time.Now()), time.Now())
		if err != nil {
			return err
		}
		if !seated {
			return fmt.Errorf("%w (%s does not hold %s's assistant seat, and only that seat answers on %s's words) — the agent holding %s's assistant seat answers it with --on-instruction (see bashy team show), or %s does",
				ErrNotYours, agent, n.Human, n.Human, n.Human, n.Human)
		}
		// A risk-tagged need stays the person's to ALLOW. A plain deny on their
		// instruction grants nothing (no option, nothing goes ahead), so the
		// assistant may record it: that is how a person clears a stale ask.
		if risk := nonDelegableRisk(n.Risk); len(risk) > 0 && (d.Verdict != VerdictDeny || d.OptionID != "") {
			return fmt.Errorf("%w (%s is not %s's delegate for this request; it carries risk %s, which only %s can allow, even on instruction; a plain deny on instruction is accepted: approve deny ID --on-instruction \"...\")",
				ErrNotYours, agent, n.Human, strings.Join(risk, ","), n.Human)
		}
		d.By, d.OnBehalfOf, d.Via, d.Instruction = agent, n.Human, ViaInstruction, instr
		return nil
	}
	if n.RequestRoute != nil {
		now := time.Now()
		scope := n.requestScope(r.Approval.Sprint, now)
		link, err := team.RequestDecider(*n.RequestRoute, scope, now)
		if err != nil {
			return err
		}
		if link.Label == "" || (link.Label == "steward" && n.stewardDeadlinePassed(now)) {
			return needDeciderRefusal(agent, n.Human)
		}
		d.By, d.OnBehalfOf, d.Via = link.Holder, n.Human, ViaAgent
		if link.Label == "steward" {
			d.Via = ViaDelegate
		}
		return nil
	}
	del, ok := ActiveDelegation(time.Now())
	if !ok || !delegationNamesCaller(del.To) || n.Route != RouteDelegate || !delegationNamesCaller(n.Delegate) ||
		!del.covers(n, r.Approval.Sprint) || NeedState(r, time.Now()) != "delegated" {
		return needDeciderRefusal(agent, n.Human)
	}
	d.By, d.OnBehalfOf, d.Via = agent, n.Human, ViaDelegate
	return nil
}

// needDeciderRefusal is the pre-chain wording, which the hitl contract pins
// byte for byte (Sprint 791 kept it; `bashy approve show` names who holds the
// request).
func needDeciderRefusal(agent, human string) error {
	return fmt.Errorf("%w (%s is not %s's delegate for this request) — if %s asked for it, the agent holding %s's assistant seat answers it with --on-instruction \"<their words>\" (see bashy team show), or %s does",
		ErrNotYours, agent, human, human, human, human)
}

// nonDelegableRisk lists a request's risk tags that no agent answers.
func nonDelegableRisk(tags []string) []string {
	var out []string
	for _, t := range normTags(tags) {
		if slices.Contains(NonDelegable, t) {
			out = append(out, t)
		}
	}
	return out
}

func (n *Need) requestHolder(sprint string, now time.Time) (string, string) {
	if n.RequestRoute == nil && n.Route == RouteDelegate && n.Delegate != "" && (n.Deadline.IsZero() || !now.After(n.Deadline)) {
		if d, ok := ActiveDelegation(now); ok && d.To == n.Delegate && d.covers(n, sprint) {
			return n.Delegate, "steward"
		}
	}
	if n.RequestRoute != nil && n.CurrentLink != "owner" && !n.stewardDeadlinePassed(now) {
		if holder, eligible := team.RequestHolder(n.CurrentLink, n.requestScope(sprint, now), now); eligible {
			return holder, n.CurrentLink
		}
	}
	return n.Human, "owner"
}

func sameHuman(a, b string) bool {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		if i := strings.LastIndexAny(s, `\/`); i >= 0 {
			s = s[i+1:]
		}
		return s
	}
	return norm(a) != "" && norm(a) == norm(b)
}

// ─── delegation ───────────────────────────────────────────────────────────────

// Delegation is the human's standing designation of an agent that answers
// needs requests on their behalf, inside a scope.
type Delegation struct {
	SchemaVersion string    `json:"schema_version"`
	Human         string    `json:"human"`
	To            string    `json:"to"`
	Kinds         []string  `json:"kinds,omitempty"`   // empty = every kind
	Sprints       []string  `json:"sprints,omitempty"` // empty = every sprint
	AllowRisk     []string  `json:"allow_risk,omitempty"`
	Created       time.Time `json:"created"`
	Expires       time.Time `json:"expires,omitzero"`
	Revoked       time.Time `json:"revoked,omitzero"`
	// Instruction is the person's words when their assistant set this
	// delegation for them (approve delegate --on-instruction); GrantedBy
	// names that agent.
	Instruction string `json:"instruction,omitempty"`
	GrantedBy   string `json:"granted_by,omitempty"`
}

// MaxInstructedDelegation caps a delegation an agent sets on the person's
// instruction; the person sets a longer one themselves.
const MaxInstructedDelegation = 24 * time.Hour

const delegationFile = "delegation.json"

func delegationPath() string { return filepath.Join(Dir(), delegationFile) }

// unattributedName is the front door's name for a session nobody can name. It
// stands for every such session, so it is never one agent.
const unattributedName = "unattributed"

// delegationNamesOneAgent reports whether a delegation's To names one agent.
// A name that stands for a class of sessions is refused when it is set, and on
// a record that carries it, from before that rule, it covers nobody.
func delegationNamesOneAgent(to string) bool {
	to = strings.TrimSpace(to)
	return to != "" && !strings.EqualFold(to, unattributedName)
}

// covers reports whether a request falls inside the delegation's scope: its
// kind and sprint match and every risk tag on it is delegable (not in the
// default non-delegable set, unless the human allowed that tag).
func (d Delegation) covers(n *Need, sprint string) bool {
	if len(d.Kinds) > 0 && !slices.Contains(d.Kinds, n.Kind) {
		return false
	}
	if len(d.Sprints) > 0 && !slices.Contains(d.Sprints, sprint) {
		return false
	}
	for _, risk := range normTags(n.Risk) {
		if slices.Contains(NonDelegable, risk) && !slices.Contains(d.AllowRisk, risk) {
			return false
		}
	}
	return true
}

// LoadDelegation reads the delegation record, active or not.
func LoadDelegation() (Delegation, bool) {
	b, err := os.ReadFile(delegationPath())
	if err != nil {
		return Delegation{}, false
	}
	var d Delegation
	if json.Unmarshal(b, &d) != nil || d.To == "" {
		return Delegation{}, false
	}
	return d, true
}

// ActiveDelegation returns the delegation if it is neither revoked nor expired,
// and names one agent: a record to a name that is nobody's covers nobody.
func ActiveDelegation(now time.Time) (Delegation, bool) {
	d, ok := LoadDelegation()
	if !ok || !delegationNamesOneAgent(d.To) || !d.Revoked.IsZero() || (!d.Expires.IsZero() && now.After(d.Expires)) {
		return Delegation{}, false
	}
	return d, true
}

// ErrHumanOnly refuses delegation changes from an agent: only the human
// designates, widens or revokes their delegate.
var ErrHumanOnly = errors.New("approve: only the human may designate or revoke a delegate")

// ErrOverrideHumanOnly refuses an override from an agent, the delegate
// included: only the human replaces a standing decision.
var ErrOverrideHumanOnly = errors.New("approve: only the human may override a decision")

// SetDelegation designates d.To as the caller's delegate, replacing any other.
func SetDelegation(d Delegation) (Delegation, error) {
	if gatewayCommand() {
		return Delegation{}, ErrHumanOnly
	}
	if agent := callerAgent(); agent != "" {
		if strings.TrimSpace(d.Instruction) == "" {
			return Delegation{}, fmt.Errorf("%w — if the person asked you to set it, rerun with --on-instruction \"<their words>\" (recorded with their words, for at most 24 hours, never widening a risk tag)", ErrHumanOnly)
		}
		if len(d.AllowRisk) > 0 {
			return Delegation{}, fmt.Errorf("%w: --allow-risk widens a non-delegable risk tag, which only the person can do themselves", ErrHumanOnly)
		}
		if limit := time.Now().Add(MaxInstructedDelegation); d.Expires.IsZero() || d.Expires.After(limit) {
			d.Expires = limit
		}
		d.Instruction, d.GrantedBy = strings.TrimSpace(d.Instruction), agent
	} else {
		if err := provePerson(); err != nil {
			return Delegation{}, fmt.Errorf("%w: %w", ErrHumanOnly, err)
		}
		d.Instruction, d.GrantedBy = "", ""
	}
	if strings.TrimSpace(d.To) == "" {
		return Delegation{}, errors.New("approve: delegate needs --to NAME")
	}
	if !delegationNamesOneAgent(d.To) {
		return Delegation{}, fmt.Errorf("approve: a delegation must name one agent: %s names nobody (bashy approve delegate --to NAME)", strconv.Quote(unattributedName))
	}
	for _, k := range d.Kinds {
		if !slices.Contains(NeedKinds, k) {
			return Delegation{}, fmt.Errorf("approve: unknown kind %q (one of %s)", k, strings.Join(NeedKinds, ", "))
		}
	}
	d.AllowRisk = normTags(d.AllowRisk)
	d.SchemaVersion, d.Human, d.Created, d.Revoked = ApproveSchemaVersion, principalName(), time.Now(), time.Time{}
	if err := writeDelegation(d); err != nil {
		return Delegation{}, err
	}
	room.Record(room.EventApproval, d.Human, "delegate:"+d.To, "delegated", d.scopeLine())
	return d, nil
}

// RevokeDelegation ends the current delegation at once.
func RevokeDelegation() (Delegation, error) {
	if gatewayCommand() || callerAgent() != "" {
		return Delegation{}, ErrHumanOnly
	}
	d, ok := LoadDelegation()
	if !ok || !d.Revoked.IsZero() {
		return Delegation{}, errors.New("approve: no active delegation to revoke")
	}
	d.Revoked = time.Now()
	if err := writeDelegation(d); err != nil {
		return Delegation{}, err
	}
	room.Record(room.EventApproval, d.Human, "delegate:"+d.To, "revoked", d.scopeLine())
	return d, nil
}

func (d Delegation) scopeLine() string {
	part := func(name string, v []string, all string) string {
		if len(v) == 0 {
			return name + "=" + all
		}
		return name + "=" + strings.Join(v, ",")
	}
	return strings.Join([]string{"to=" + d.To, part("kinds", d.Kinds, "all"),
		part("sprints", d.Sprints, "all"), part("allow-risk", d.AllowRisk, "none")}, " ") + d.instructedSuffix()
}

func (d Delegation) instructedSuffix() string {
	if d.GrantedBy == "" {
		return ""
	}
	return " set-by=" + d.GrantedBy + " on-instruction until=" + d.Expires.Format(time.RFC3339)
}

func writeDelegation(d Delegation) error {
	if err := ensureDir(Dir()); err != nil {
		return err
	}
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(Dir(), ".delegation-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), delegationPath())
}

// ─── override ─────────────────────────────────────────────────────────────────

// Override replaces the standing decision on a needs request with the human's
// own. The prior decision is kept beside it (decision.N.json), so the record
// still says what the delegate decided and that the human overrode it.
//
// There is never a moment without a decision: the prior one is first linked to
// its archive name, then the new one is renamed over decision.json in one step.
// A plain answer racing the override therefore still meets ErrDecided, and a
// crash leaves either the old decision or the new one, never none. Overrides of
// one request are serialised by an exclusive lock file.
func Override(idOrPrefix string, d Decision, opt DecideOpts) (Request, error) {
	r, err := Find(idOrPrefix)
	if err != nil {
		return Request{}, err
	}
	if !r.IsNeed() {
		return Request{}, errors.New("approve: --override applies to needs requests only")
	}
	// Only the human overrides; an agent (the delegate included) is refused.
	if gatewayCommand() || opt.Caller.Human == "" && callerAgent() != "" {
		return Request{}, ErrOverrideHumanOnly
	}
	if d.Verdict != VerdictAllow && d.Verdict != VerdictDeny {
		return Request{}, fmt.Errorf("ask: verdict must be allow or deny, got %q", d.Verdict)
	}
	if err := checkNeedDecider(r, &d, opt); err != nil {
		return Request{}, err
	}
	// Serialize the override and its rule transition with owner handoffs.
	routeLock, err := lockApprovalRoutes()
	if err != nil {
		return Request{}, err
	}
	defer routeLock.Release()
	dir := requestDir(r.ID)
	unlock, err := lockOverride(dir)
	if err != nil {
		return Request{}, err
	}
	defer unlock()
	prior, ok := LoadDecision(r.ID)
	if !ok {
		return Request{}, errors.New("approve: nothing to override: the request is undecided")
	}
	n := 1
	for ; ; n++ {
		err := os.Link(filepath.Join(dir, decisionFile), filepath.Join(dir, fmt.Sprintf("decision.%d.json", n)))
		if err == nil {
			break
		}
		if !os.IsExist(err) {
			return Request{}, fmt.Errorf("approve: keeping the prior decision: %w", err)
		}
	}
	d.Always = false
	d.Via = firstNonEmpty(opt.Via, d.Via, ViaHuman)
	d.At = time.Now()
	d.RecordID = approvalDecisionID(r, d)
	d.Overrides = fmt.Sprintf("%s by %s via %s", prior.Verdict, prior.By, prior.Via)
	row := approvalRecord(r, d, opt, approvalDecisionID(r, prior))
	if err := replaceDecision(dir, storedDecision{d, &row}); err != nil {
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("decision.%d.json", n)))
		return Request{}, err
	}
	archiveErr := publishApprovalRow(dir, row, false)
	room.Record(room.EventApproval, d.By, approvalTarget(r), d.Verdict,
		fmt.Sprintf("%s via %s (token %s, overrides %s)", d.Verdict, d.Via, r.Approval.Token, d.Overrides))
	wakeRequester(r, d)
	return r, archiveErr
}

// lockOverride takes the per-request override lock; a lock older than a minute
// is a crashed override's and is taken over.
func lockOverride(dir string) (func(), error) {
	path := filepath.Join(dir, "override.lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY|noFollow, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if fi, serr := os.Stat(path); serr == nil && time.Since(fi.ModTime()) > time.Minute {
			_ = os.Remove(path)
			continue
		}
		break
	}
	return nil, errors.New("approve: another override of this request is in progress; try again")
}

// replaceDecision publishes d over decision.json in one rename.
func replaceDecision(dir string, d storedDecision) error {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".decision-*")
	if err != nil {
		return fmt.Errorf("ask: recording the decision: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, decisionFile))
}

// PriorDecisions lists the decisions an override replaced, oldest first.
func PriorDecisions(id string) []Decision {
	var out []Decision
	for n := 1; ; n++ {
		b, err := os.ReadFile(filepath.Join(requestDir(id), fmt.Sprintf("decision.%d.json", n)))
		if err != nil {
			return out
		}
		var d Decision
		if json.Unmarshal(b, &d) == nil {
			out = append(out, d)
		}
	}
}

// wakeRequester rings the agent that raised a needs request, so a waiting
// sprint manager continues: one subject-only notification to its inbox. A
// notice that cannot be delivered never fails the answer; it is written on the
// request with its cause and the command that reaches the requester, so the
// silence is visible on `bashy approve show`. A request answered by its own
// requester delivers nothing.
func wakeRequester(r Request, d Decision) {
	n := r.Approval.Need
	if n == nil || n.From == "" || n.From == d.By {
		return
	}
	subject := fmt.Sprintf("approve %s answered: %s", shortID(r.ID), d.Verdict)
	if d.OptionID != "" {
		subject += " " + d.OptionID
	}
	if d.OnBehalfOf != "" {
		subject += " by " + d.By + " for " + d.OnBehalfOf
	}
	if d.Via == viaQuestionRefused {
		subject = "Question needs revision: bashy approve show " + r.ID
	}
	rec := Delivery{To: n.From, Notice: "sent", At: time.Now()}
	if err := notifyFn(d.By, n.From, subject); err != nil {
		rec.Notice = "undeliverable"
		rec.NoticeCause = err.Error()
		rec.Reach = fmt.Sprintf("bashy mb send %s %q", n.From, "bashy approve show "+r.ID)
	}
	rec.Steer, rec.SteerCause = steerRequester(n.From, d.By, steerLine(r, d))
	_ = writeDelivery(r.ID, rec)
}

// SteerRequester puts one line into the live steerable session named session,
// through the guard of `bashy chat steer` (a visible trust, sign-in or approval
// prompt refuses). pkg/chat sets it; it returns ErrNotSteerable when no live
// steerable session has that name.
var SteerRequester func(session, from, line string) error

// ErrNotSteerable reports a requester with no live steerable session.
var ErrNotSteerable = errors.New("no live steerable session by that name")

// plainOptionID is an option id the steer line may carry: a plain token.
var plainOptionID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)

// steerLine is the one line an answer puts into the requester's session. It is
// built from fixed words, the request id, the verdict and a plain option id
// only: no title, prompt, option label, reason or answerer's text, ever, so
// nothing a person or a request wrote reaches an agent as an instruction.
func steerLine(r Request, d Decision) string {
	if d.Via == viaQuestionRefused {
		return "bashy approve: request " + r.ID + " needs revision; details: bashy approve show " + r.ID
	}
	verdict := "deny"
	if d.Verdict == VerdictAllow {
		verdict = "allow"
	}
	line := "bashy approve: request " + r.ID + " answered " + verdict
	if plainOptionID.MatchString(d.OptionID) {
		line += ", option " + d.OptionID
	}
	return line + "; details: bashy approve show " + r.ID
}

// steerRequester continues the requester's live session with line and says
// what happened, for the delivery record.
func steerRequester(session, from, line string) (outcome, cause string) {
	if SteerRequester == nil {
		return "not made", "this process cannot steer sessions"
	}
	err := SteerRequester(session, from, line)
	switch {
	case err == nil:
		return "delivered", ""
	case errors.Is(err, ErrNotSteerable):
		return "not made", session + ": " + err.Error() + "; the inbox notice stands"
	default:
		return "refused", err.Error()
	}
}

// Delivery is what an answer delivered to the request's requester, written on
// the request beside its decision and shown by `bashy approve show`.
type Delivery struct {
	To          string    `json:"to"`
	Notice      string    `json:"notice"` // sent | undeliverable
	NoticeCause string    `json:"notice_cause,omitempty"`
	Reach       string    `json:"reach,omitempty"` // the command that reaches the requester
	Steer       string    `json:"steer,omitempty"` // delivered | not made | refused
	SteerCause  string    `json:"steer_cause,omitempty"`
	At          time.Time `json:"at"`
}

const deliveryFile = "delivery.json"

func writeDelivery(id string, rec Delivery) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	dir := requestDir(id)
	tmp, err := os.CreateTemp(dir, ".delivery-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, deliveryFile))
}

// LoadDelivery reads the delivery record of an answered request.
func LoadDelivery(id string) (Delivery, bool) {
	b, err := os.ReadFile(filepath.Join(requestDir(id), deliveryFile))
	if err != nil {
		return Delivery{}, false
	}
	var rec Delivery
	if json.Unmarshal(b, &rec) != nil {
		return Delivery{}, false
	}
	return rec, true
}

// notifyFn is bus.NotifyEvent, a seam for tests.
var notifyFn = bus.NotifyEvent

// ForgetNeed withdraws every needs request raised with key, pending or
// decided: the request and its decision are removed, so raising the same
// key again asks afresh. It is the approve path's own revoke, used by a
// full undo (for example `apps remove`) to withdraw the approvals an add,
// build or registration raised. It returns how many requests were removed.
func ForgetNeed(key string) (int, error) {
	if strings.TrimSpace(key) == "" {
		return 0, errors.New("ask: key: needs a key")
	}
	lock, err := lockApprovalRoutes()
	if err != nil {
		return 0, err
	}
	defer lock.Release()
	all, err := ListApprovals()
	if err != nil {
		return 0, err
	}
	removed := 0
	for _, r := range all {
		if r.IsNeed() && r.Approval.Need.Key == key {
			if d, ok := LoadDecision(r.ID); ok {
				// Record the withdrawal before removing the request. The
				// next raise must ask afresh even though audit rows survive.
				row := approvalRecord(r, Decision{By: needHuman(), Via: viaForgotten}, DecideOpts{}, d.RecordID)
				if err := decision.Append(row); err != nil {
					return removed, fmt.Errorf("approve: record withdrawal of %s: %w — check BASHY_HOME and run bashy approve show %s", r.ID, err, r.ID)
				}
			}
			if err := os.RemoveAll(requestDir(r.ID)); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// findNeedByKey resolves key:K, the handle a requester can keep instead of an
// id: the undecided needs request raised with --key K, else the newest decided
// one.
func findNeedByKey(key string) (Request, error) {
	if strings.TrimSpace(key) == "" {
		return Request{}, errors.New("ask: key: needs a key")
	}
	if r, ok := findPendingNeed(key); ok {
		return r, nil
	}
	all, err := ListApprovals() // newest first
	if err != nil {
		return Request{}, err
	}
	for _, r := range all {
		if r.IsNeed() && r.Approval.Need.Key == key {
			return r, nil
		}
	}
	return Request{}, fmt.Errorf("ask: no needs request with key %q", key)
}

// syncLegacyRoute keeps Route and Delegate meaning exactly what they meant
// before the chain (Sprint 791): "human" while the request rests with the
// person, "delegate" plus Delegate while an agent link holds it on the
// person's behalf. The chain fields (chain, current_link, holder, hops,
// next_climb) are the full picture; readers of route/delegate keep working.
func (n *Need) syncLegacyRoute() {
	if n == nil || n.RequestRoute == nil {
		return
	}
	if n.CurrentLink == "" || n.CurrentLink == "owner" {
		n.Route, n.Delegate = RouteHuman, ""
		return
	}
	n.Route, n.Delegate = RouteDelegate, n.Holder
}

// The inherited gateway ceiling can only restrict decisions. Neither
// a caller reference nor an assistant label identifies a human here.
func gatewayCommand() bool {
	return os.Getenv("BASHY_GATEWAY_CAP") != ""
}
