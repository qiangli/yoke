package ask

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Owner rules are data the owner writes and code checks (Sprint 812). A
// delegated agent's allow stands only when a rule grants it; the owner's own
// decisions are never checked. Nothing here names an app or a domain: a rule
// matches on the request's kind, tier, source and declared labels, and may
// cap one declared numeric field.

// RuleAllow values a rule may carry.
const (
	RuleApprove = "approve"
	RuleOwner   = "owner"
)

// NoRule is recorded on a decision no rule granted (the owner's own, or one
// made while no rules file exists).
const NoRule = "no rule"

// RuleOwnerInstruction marks an agent's answer whose authority is the
// person's own instruction rather than an owner rule.
const RuleOwnerInstruction = "owner instruction"

type RuleMatch struct {
	Kind   string   `yaml:"kind" json:"kind,omitempty"`
	Tier   string   `yaml:"tier" json:"tier,omitempty"`
	Source string   `yaml:"source" json:"source,omitempty"`
	Labels []string `yaml:"labels" json:"labels,omitempty"`
}

type RuleLimit struct {
	Field string  `yaml:"field" json:"field"`
	Max   float64 `yaml:"max" json:"max"`
	Unit  string  `yaml:"unit" json:"unit"`
}

type Rule struct {
	ID    string     `yaml:"id" json:"id"`
	Match RuleMatch  `yaml:"match" json:"match"`
	Limit *RuleLimit `yaml:"limit" json:"limit,omitempty"`
	Allow string     `yaml:"allow" json:"allow"`
}

type ParkEntry struct {
	Tier string `yaml:"tier" json:"tier"`
	Kind string `yaml:"kind" json:"kind"`
}

// TriageSection is the triage section of a rules file, consumed later by the
// admin skill-script.
type TriageSection struct {
	Runtime string      `yaml:"runtime" json:"runtime,omitempty"`
	Bug     string      `yaml:"bug" json:"bug,omitempty"`
	Feature string      `yaml:"feature" json:"feature,omitempty"`
	Park    []ParkEntry `yaml:"park" json:"park,omitempty"`
}

type RulesFile struct {
	Supervise SupervisionLimits `yaml:"supervise" json:"supervise"`
	Rules     []Rule            `yaml:"rules" json:"rules,omitempty"`
	Triage    TriageSection     `yaml:"triage" json:"triage,omitempty"`
}

// FieldValue is one numeric field a request declares, as field=value:unit.
type FieldValue struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Unit  string  `json:"unit,omitempty"`
}

// ParseFieldValue parses "field=value:unit" (the unit may be omitted).
func ParseFieldValue(s string) (FieldValue, error) {
	name, rest, ok := strings.Cut(s, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" {
		return FieldValue{}, fmt.Errorf("approve: --field %q is not field=value:unit — write it as e.g. --field amount=10:unit", s)
	}
	num, unit, _ := strings.Cut(rest, ":")
	v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
	if err != nil {
		return FieldValue{}, fmt.Errorf("approve: --field %q has a non-numeric value — write it as field=value:unit with a number before the colon", s)
	}
	return FieldValue{Name: name, Value: v, Unit: strings.TrimSpace(unit)}, nil
}

func bashyHome() string {
	if h := strings.TrimSpace(os.Getenv("BASHY_HOME")); h != "" {
		return h
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".bashy")
}

func validAppName(app string) bool {
	if app == "" || app == "." || app == ".." {
		return false
	}
	return !strings.ContainsAny(app, `/\`) && !strings.Contains(app, "..")
}

// rulesCandidates lists where rules may live for app, most specific first.
// Only the bashy home is ever consulted — never the app's source tree or the
// working directory.
func rulesCandidates(app string) []string {
	home := bashyHome()
	var out []string
	if app != "" {
		out = append(out, filepath.Join(home, "shape", app, "rules.yaml"))
	}
	return append(out, filepath.Join(home, "approve-rules.yaml"))
}

// LoadRules reads the rules file in force for app ("" selects the host
// default only). It returns (nil, "", nil) when no rules file exists.
func LoadRules(app string) (*RulesFile, string, error) {
	if app != "" && !validAppName(app) {
		return nil, "", fmt.Errorf("approve rules: app %q is not a plain name — name the app as one path component, e.g. the directory under shape/", app)
	}
	for _, path := range rulesCandidates(app) {
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, path, fmt.Errorf("approve rules: reading %s: %w — check the file is readable and retry", path, err)
		}
		rf, err := ParseRules(b, path)
		if err != nil {
			return nil, path, err
		}
		return rf, path, nil
	}
	return nil, "", nil
}

// ParseRules parses rules strictly: an unknown key anywhere is refused with
// its cause and the fix.
func ParseRules(b []byte, path string) (*RulesFile, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	rf := RulesFile{Supervise: DefaultSupervisionLimits()}
	if err := dec.Decode(&rf); err != nil {
		return nil, fmt.Errorf("approve rules: %s: %v — remove the offending key or fix its value; the schema is rules: [{id, match: {kind, tier, source, labels}, limit: {field, max, unit}, allow: approve|owner}] and triage: {runtime, bug, feature, park: [{tier, kind}]} (see pkg/ask/testdata/rules.example.yaml)", path, err)
	}
	l := rf.Supervise
	if l.SupervisorBand < 1 || l.SupervisorBand > 5 {
		return nil, fmt.Errorf("invalid supervisor_band in %s; run $EDITOR %q and set supervise.supervisor_band to 1-5", path, path)
	}
	if l.StallFresh <= 0 || l.StallClaimed <= 0 {
		return nil, fmt.Errorf("approve rules: %s: stall_fresh and stall_claimed must be positive durations", path)
	}
	if (l.Priority != "p0" && l.Priority != "p1" && l.Priority != "p2" && l.Priority != "p3") || l.MaxDepth < 0 || l.RootSprints < 0 || l.Failures < 1 {
		return nil, fmt.Errorf("approve rules: %s: invalid supervise limits — use priority p0-p3, nonnegative max_depth and root_sprints, and positive failures", path)
	}
	seen := map[string]bool{}
	for i := range rf.Rules {
		r := &rf.Rules[i]
		if strings.TrimSpace(r.ID) == "" {
			return nil, fmt.Errorf("approve rules: %s: rule %d has no id — give every rule an id so a decision can record which rule allowed it", path, i+1)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("approve rules: %s: rule id %q is used twice — give each rule a unique id", path, r.ID)
		}
		seen[r.ID] = true
		if r.Allow != RuleApprove && r.Allow != RuleOwner {
			return nil, fmt.Errorf("approve rules: %s: rule %q has allow: %q — write allow: approve (a delegate may allow it) or allow: owner (only the owner may)", path, r.ID, r.Allow)
		}
		r.Match.Labels = normTags(r.Match.Labels)
		if r.Limit != nil && (strings.TrimSpace(r.Limit.Field) == "" || strings.TrimSpace(r.Limit.Unit) == "") {
			return nil, fmt.Errorf("approve rules: %s: rule %q has a limit without field and unit — write limit: {field: NAME, max: N, unit: UNIT} or drop the limit", path, r.ID)
		}
	}
	for i, p := range rf.Triage.Park {
		if strings.TrimSpace(p.Tier) == "" || strings.TrimSpace(p.Kind) == "" {
			return nil, fmt.Errorf("approve rules: %s: triage park entry %d needs both tier and kind — write park: [{tier: T, kind: K}]", path, i+1)
		}
	}
	return &rf, nil
}

// TriagePolicy returns the triage section of the rules in force for app.
// With no rules file it returns the zero policy and no error.
func TriagePolicy(app string) (TriageSection, error) {
	rf, _, err := LoadRules(app)
	if err != nil {
		return TriageSection{}, err
	}
	if rf == nil {
		return TriageSection{}, nil
	}
	return rf.Triage, nil
}

func (rf *RulesFile) matches(r Rule, req Request) bool {
	n := req.Approval.Need
	m := r.Match
	if m.Kind != "" && m.Kind != n.Kind {
		return false
	}
	if m.Tier != "" && !strings.EqualFold(m.Tier, n.Tier) {
		return false
	}
	if m.Source != "" && m.Source != req.Approval.Source {
		return false
	}
	for _, want := range m.Labels {
		if !containsFold(n.Labels, want) {
			return false
		}
	}
	return true
}

func containsFold(list []string, want string) bool {
	for _, s := range list {
		if strings.EqualFold(s, want) {
			return true
		}
	}
	return false
}

func (n *Need) field(name string) (FieldValue, bool) {
	for _, f := range n.Fields {
		if strings.EqualFold(f.Name, name) {
			return f, true
		}
	}
	return FieldValue{}, false
}

type ruleVerdict struct {
	allowed bool
	ruleID  string
	cause   string
}

// evaluate checks a delegated allow against rf. A nil rf means no rules file
// exists: the delegation stands as before and the decision records NoRule.
func (rf *RulesFile) evaluate(req Request) ruleVerdict {
	if rf == nil {
		return ruleVerdict{allowed: true, ruleID: NoRule}
	}
	var grant *Rule
	var violation string
	for i := range rf.Rules {
		r := &rf.Rules[i]
		if !rf.matches(*r, req) {
			continue
		}
		if r.Allow != RuleApprove {
			continue
		}
		if r.Limit == nil {
			if grant == nil {
				grant = r
			}
			continue
		}
		f, ok := req.Approval.Need.field(r.Limit.Field)
		if !ok {
			continue // this rule cannot grant: its capped field was not declared
		}
		if !strings.EqualFold(f.Unit, r.Limit.Unit) {
			violation = fmt.Sprintf("rule %q caps %s in %s but the request declares it in %s", r.ID, r.Limit.Field, r.Limit.Unit, f.Unit)
			continue
		}
		if f.Value > r.Limit.Max {
			violation = fmt.Sprintf("rule %q caps %s at %v %s but the request declares %v %s", r.ID, r.Limit.Field, r.Limit.Max, r.Limit.Unit, f.Value, f.Unit)
			continue
		}
		if grant == nil {
			grant = r
		}
	}
	if violation != "" {
		return ruleVerdict{cause: violation}
	}
	if grant != nil {
		return ruleVerdict{allowed: true, ruleID: grant.ID}
	}
	return ruleVerdict{cause: "no rule with allow: approve matches this request"}
}

// checkDelegatedAllow loads the rules in force for the request's app and
// evaluates a delegated agent's allow against them.
func checkDelegatedAllow(req Request) (ruleVerdict, string, error) {
	app := ""
	if req.Approval != nil && req.Approval.Need != nil {
		app = req.Approval.Need.App
	}
	// Owner rules govern app-scoped requests only (a shaped app's issue
	// workflow, Sprint 812). A request that names no app — a sprint gate, a
	// host action — keeps the delegation as it was.
	if strings.TrimSpace(app) == "" {
		return ruleVerdict{allowed: true, ruleID: NoRule}, "", nil
	}
	rf, path, err := LoadRules(app)
	if err != nil {
		return ruleVerdict{}, path, err
	}
	return rf.evaluate(req), path, nil
}

// escalateToOwner moves a pending needs request to the owner, the existing
// human route, after a delegated allow was refused by the rules.
func escalateToOwner(r Request) error {
	n := r.Approval.Need
	if n.RequestRoute != nil {
		n.CurrentLink = "owner"
		n.Holder = n.Human
		n.OwnerNoticePending = true
	}
	n.Route, n.Delegate = RouteHuman, ""
	return deliverClimbedRequest(r)
}
