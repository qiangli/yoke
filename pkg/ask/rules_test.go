package ask

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeRules installs content as app's rules file (or the host default when
// app is "") under the isolated bashy home.
func writeRules(t *testing.T, app, content string) string {
	t.Helper()
	home := os.Getenv("BASHY_HOME")
	path := filepath.Join(home, "approve-rules.yaml")
	if app != "" {
		path = filepath.Join(home, "shape", app, "rules.yaml")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// delegatedAllow sets up a delegation to steward-agent, raises a need as the
// human, then has the agent allow it. It returns the request id and the
// error from the agent's Decide (nil when the allow stood).
func delegatedAllow(t *testing.T, spec NeedSpec) (string, error) {
	t.Helper()
	asHuman(t) // designating a delegate is the human's act
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	if spec.App == "" {
		spec.App = "shop" // owner rules govern app-scoped requests only
	}
	r, err := RaiseNeed(spec)
	if err != nil {
		t.Fatal(err)
	}
	asAgent(t, "steward-agent")
	_, err = Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{})
	return r.ID, err
}

const discountRules = `
rules:
  - id: small-discount
    match: {kind: approval, labels: [discount]}
    limit: {field: discount, max: 15, unit: percent}
    allow: approve
`

func TestLabelRuleAllowsAndRecordsRuleID(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", discountRules)
	id, err := delegatedAllow(t, NeedSpec{
		Kind: "approval", Title: "Apply the discount?",
		Labels: []string{"discount"}, Fields: []FieldValue{{Name: "discount", Value: 10, Unit: "percent"}},
	})
	if err != nil {
		t.Fatalf("delegated allow under a granting rule: %v", err)
	}
	d, ok := LoadDecision(id)
	if !ok || !d.Allowed() {
		t.Fatalf("decision not recorded: %+v", d)
	}
	if d.RuleID != "small-discount" {
		t.Fatalf("RuleID = %q, want the granting rule id", d.RuleID)
	}
	if d.Via != ViaDelegate && d.Via != ViaAgent {
		t.Fatalf("decision should be a delegated one, via=%q", d.Via)
	}
}

func TestNumericLimitAllowsAtMaxAndRefusesAbove(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", discountRules)
	atMax, err := delegatedAllow(t, NeedSpec{
		Kind: "approval", Title: "Discount at the cap?",
		Labels: []string{"discount"}, Fields: []FieldValue{{Name: "discount", Value: 15, Unit: "percent"}},
	})
	if err != nil {
		t.Fatalf("allow at max: %v", err)
	}
	if d, ok := LoadDecision(atMax); !ok || d.RuleID != "small-discount" {
		t.Fatalf("at-max decision: %+v ok=%v", d, ok)
	}

	above, err := delegatedAllow(t, NeedSpec{
		Kind: "approval", Title: "Discount over the cap?",
		Labels: []string{"discount"}, Fields: []FieldValue{{Name: "discount", Value: 20, Unit: "percent"}},
	})
	if err == nil || !strings.Contains(err.Error(), "small-discount") {
		t.Fatalf("allow above max: %v, want a refusal naming the rule", err)
	}
	if _, ok := LoadDecision(above); ok {
		t.Fatal("a refused allow must not record a decision")
	}
	r := mustFind(t, above)
	if r.Approval.Need.CurrentLink != "owner" || NeedState(r, time.Now()) != "open" {
		t.Fatalf("refused allow must escalate to the owner: link=%q state=%q", r.Approval.Need.CurrentLink, NeedState(r, time.Now()))
	}
}

func TestUnitMismatchRefuses(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", discountRules)
	id, err := delegatedAllow(t, NeedSpec{
		Kind: "approval", Title: "Discount in another unit?",
		Labels: []string{"discount"}, Fields: []FieldValue{{Name: "discount", Value: 10, Unit: "usd"}},
	})
	if err == nil || !strings.Contains(err.Error(), "usd") {
		t.Fatalf("unit mismatch: %v, want a refusal naming the units", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("a refused allow must not record a decision")
	}
}

func TestNoMatchingRuleEscalatesToOwner(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", `
rules:
  - id: opening-hours-change
    match: {kind: decision, labels: [opening-hours]}
    allow: owner
`)
	id, err := delegatedAllow(t, NeedSpec{
		Kind: "decision", Title: "Change the opening hours?", Labels: []string{"opening-hours"},
	})
	if err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("owner-reserved request: %v, want escalation wording", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("an escalated request must stay undecided")
	}
	r := mustFind(t, id)
	if !NeedsHuman(r, time.Now()) {
		t.Fatalf("escalated request must wait on the human, state=%q", NeedState(r, time.Now()))
	}
	// The owner can then decide it directly.
	asHuman(t)
	if _, err := Decide(id, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
		t.Fatalf("owner deciding after escalation: %v", err)
	}
}

func TestOwnerBypassesRules(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", `
rules:
  - id: opening-hours-change
    match: {kind: decision, labels: [opening-hours]}
    allow: owner
`)
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	r, err := RaiseNeed(NeedSpec{Kind: "decision", Title: "Change the opening hours?", Labels: []string{"opening-hours"}})
	if err != nil {
		t.Fatal(err)
	}
	// Still the human (no agent identity): never rule-checked.
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
		t.Fatalf("owner allow must bypass the rules: %v", err)
	}
	if d, ok := LoadDecision(r.ID); !ok || d.RuleID != NoRule {
		t.Fatalf("owner decision RuleID = %q, want %q", d.RuleID, NoRule)
	}
}

func TestRulesInAppSourceDirAreIgnored(t *testing.T) {
	isolateNeeds(t)
	// The bashy home reserves this to the owner...
	writeRules(t, "shop", `
rules:
  - id: opening-hours-change
    match: {kind: decision, labels: [opening-hours]}
    allow: owner
`)
	// ...while a permissive rules.yaml sits in a fake app source tree and in
	// the working directory. Neither may be consulted.
	src := t.TempDir()
	granting := []byte("rules:\n  - id: anything\n    match: {kind: decision}\n    allow: approve\n")
	if err := os.WriteFile(filepath.Join(src, "rules.yaml"), granting, 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(src); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	id, err := delegatedAllow(t, NeedSpec{
		Kind: "decision", Title: "Change the opening hours?", Labels: []string{"opening-hours"}, App: "shop",
	})
	if err == nil {
		t.Fatal("a rules file in the app source dir must be ignored, but the delegated allow stood")
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("an escalated request must stay undecided")
	}
}

func TestPerAppRulesBeatHostDefaultAndTriageIsReturned(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "", `
rules:
  - id: anything
    match: {kind: decision}
    allow: approve
triage: {runtime: p9, bug: p8, feature: p7}
`)
	writeRules(t, "shop", `
rules:
  - id: shop-only
    match: {kind: decision, labels: [opening-hours]}
    allow: approve
triage: {runtime: p0, bug: p1, feature: p2, park: [{tier: p2, kind: feature}]}
`)
	tri, err := TriagePolicy("shop")
	if err != nil {
		t.Fatal(err)
	}
	if tri.Runtime != "p0" || tri.Bug != "p1" || tri.Feature != "p2" || len(tri.Park) != 1 || tri.Park[0].Tier != "p2" {
		t.Fatalf("TriagePolicy(shop) = %+v", tri)
	}
	host, err := TriagePolicy("")
	if err != nil || host.Runtime != "p9" {
		t.Fatalf("TriagePolicy(\"\") = %+v, %v", host, err)
	}
	id, err := delegatedAllow(t, NeedSpec{
		Kind: "decision", Title: "Change the opening hours?", Labels: []string{"opening-hours"}, App: "shop",
	})
	if err != nil {
		t.Fatalf("per-app rule should grant: %v", err)
	}
	if d, _ := LoadDecision(id); d.RuleID != "shop-only" {
		t.Fatalf("RuleID = %q, want shop-only", d.RuleID)
	}
}

func TestUnknownRuleKeysAreRefused(t *testing.T) {
	isolateNeeds(t)
	for name, content := range map[string]string{
		"top level":  "rules: []\nbogus: 1\n",
		"rule":       "rules:\n  - {id: x, allow: approve, bogus: 1}\n",
		"match":      "rules:\n  - {id: x, allow: approve, match: {bogus: 1}}\n",
		"limit":      "rules:\n  - {id: x, allow: approve, limit: {field: f, max: 1, unit: u, bogus: 1}}\n",
		"triage":     "triage: {bogus: p0}\n",
		"bad allow":  "rules:\n  - {id: x, allow: maybe}\n",
		"missing id": "rules:\n  - {allow: approve}\n",
	} {
		if _, err := ParseRules([]byte(content), "rules.yaml"); err == nil {
			t.Fatalf("%s: unknown or invalid rules accepted", name)
		} else if !strings.Contains(err.Error(), "approve rules") {
			t.Fatalf("%s: error lacks cause/fix wording: %v", name, err)
		}
	}
	// A broken rules file also refuses a delegated allow (fail closed).
	path := writeRules(t, "", "rules: []\nbogus: 1\n")
	if _, _, err := LoadRules(""); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("LoadRules error should name the file: %v", err)
	}
}

func TestExampleFixtureParses(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRules(b, "rules.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(rf.Rules) != 2 || rf.Triage.Runtime != "p0" || len(rf.Triage.Park) != 1 {
		t.Fatalf("example fixture: %+v", rf)
	}
}

func TestParseFieldValue(t *testing.T) {
	fv, err := ParseFieldValue("discount=10:percent")
	if err != nil || fv.Name != "discount" || fv.Value != 10 || fv.Unit != "percent" {
		t.Fatalf("ParseFieldValue = %+v, %v", fv, err)
	}
	for _, bad := range []string{"discount", "=10:percent", "discount=abc:percent"} {
		if _, err := ParseFieldValue(bad); err == nil {
			t.Fatalf("ParseFieldValue(%q) accepted", bad)
		}
	}
}

func TestApproveRequestLabelAndFieldFlags(t *testing.T) {
	isolateNeeds(t)
	id := raise(t, "--kind", "approval", "--title", "Apply the discount?",
		"--label", "discount", "--field", "discount=10:percent", "--app", "shop")
	r := mustFind(t, id)
	n := r.Approval.Need
	if len(n.Labels) != 1 || n.Labels[0] != "discount" || len(n.Fields) != 1 || n.Fields[0].Value != 10 || n.App != "shop" {
		t.Fatalf("request flags not stored: %+v", n)
	}
	if _, _, err := runApprove(t, "request", "--kind", "approval", "--title", "Bad field", "--field", "nope"); err == nil {
		t.Fatal("a malformed --field must fail")
	}
}

// A request that names no app is outside the owner rules: a delegated allow
// stands even when a host default rules file exists (Sprint 812 scope).
func TestRulesIgnoreRequestsWithoutApp(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "approve-rules.yaml"), []byte("rules: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v, _, err := checkDelegatedAllow(Request{Approval: &Approval{Need: &Need{}}})
	if err != nil || !v.allowed || v.ruleID != NoRule {
		t.Fatalf("verdict = %+v, %v; want allowed with no rule", v, err)
	}
}

// --at starts a typed request at a named chain link, as an app's decision
// raised by the console on the owner's behalf (Sprint 824 S7): the link is
// where the route begins, and it needs --kind and excludes --from.
func TestApproveRequestAtFlag(t *testing.T) {
	isolateNeeds(t)
	if _, _, err := runApprove(t, "request", "--at", "steward", "--", "true"); err == nil {
		t.Fatal("--at without --kind must fail")
	}
	if _, _, err := runApprove(t, "request", "--kind", "decision", "--title", "Both", "--at", "steward", "--from", "steward"); err == nil {
		t.Fatal("--at with --from must fail")
	}
	id := raise(t, "--kind", "decision", "--title", "Confirm the booking?", "--option", "confirm", "--option", "decline", "--at", "steward", "--app", "professional")
	r := mustFind(t, id)
	if n := r.Approval.Need; n == nil || n.RequestRoute == nil || len(n.RequestRoute.Chain) == 0 || n.RequestRoute.Chain[0] != "steward" {
		t.Fatalf("route does not start at the named link: %+v", r.Approval.Need)
	}
}
