package ask

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const rulesCmdFixture = `
rules:
  - id: small-discount
    match: {kind: approval, labels: [discount]}
    limit: {field: discount, max: 15, unit: percent}
    allow: approve
triage: {runtime: p0, bug: p1, feature: p2, park: [{tier: p2, kind: feature}]}
`

func TestRulesPathShowCheck(t *testing.T) {
	isolateNeeds(t)
	path := writeRules(t, "shop", rulesCmdFixture)

	out, _, err := runApprove(t, "rules", "path", "shop")
	if err != nil || strings.TrimSpace(out) != path {
		t.Fatalf("rules path = %q, %v; want %q", out, err, path)
	}
	// Host fallback and none.
	out, _, err = runApprove(t, "rules", "path", "other")
	if err != nil || strings.TrimSpace(out) != "none" {
		t.Fatalf("rules path other = %q, %v; want none", out, err)
	}
	writeRules(t, "", rulesCmdFixture)
	hostPath := filepath.Join(os.Getenv("BASHY_HOME"), "approve-rules.yaml")
	out, _, err = runApprove(t, "rules", "path", "other")
	if err != nil || strings.TrimSpace(out) != hostPath {
		t.Fatalf("rules path fallback = %q, %v; want %q", out, err, hostPath)
	}

	out, _, err = runApprove(t, "rules", "show", "shop", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var show rulesShowView
	if err := json.Unmarshal([]byte(out), &show); err != nil {
		t.Fatalf("show json: %v\n%s", err, out)
	}
	if show.Path != path || len(show.Rules) != 1 || show.Rules[0].ID != "small-discount" {
		t.Fatalf("show = %+v", show)
	}
	if show.Triage.Runtime != "p0" || show.Triage.Bug != "p1" || show.Triage.Feature != "p2" || len(show.Triage.Park) != 1 || show.Triage.Park[0] != (ParkEntry{Tier: "p2", Kind: "feature"}) {
		t.Fatalf("show triage = %+v", show.Triage)
	}
	out, _, err = runApprove(t, "rules", "show", "shop")
	if err != nil || !strings.Contains(out, "small-discount") || !strings.Contains(out, "p0") {
		t.Fatalf("show text = %q, %v", out, err)
	}

	check := func(args ...string) rulesCheckView {
		t.Helper()
		full := append([]string{"rules", "check", "shop"}, args...)
		full = append(full, "--json")
		out, errOut, err := runApprove(t, full...)
		if err != nil {
			t.Fatalf("check %v: %v (%s)", args, err, errOut)
		}
		var v rulesCheckView
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("check json: %v\n%s", err, out)
		}
		return v
	}
	// Label grant at max.
	if v := check("--kind", "approval", "--label", "discount", "--field", "discount=15:percent"); !v.Allowed || v.RuleID != "small-discount" || v.Path != path {
		t.Fatalf("check at max = %+v", v)
	}
	// Above max: denied but exit 0 (check helper fails on error).
	if v := check("--kind", "approval", "--label", "discount", "--field", "discount=20:percent"); v.Allowed || !strings.Contains(v.Cause, "small-discount") {
		t.Fatalf("check above max = %+v", v)
	}
	// No match.
	if v := check("--kind", "approval", "--label", "other"); v.Allowed || v.Cause == "" {
		t.Fatalf("check no match = %+v", v)
	}
	// Text form also exits 0 when denied.
	out, _, err = runApprove(t, "rules", "check", "shop", "--kind", "approval", "--label", "other")
	if err != nil || !strings.Contains(out, "allowed: false") {
		t.Fatalf("check text denied = %q, %v", out, err)
	}
}

func TestRulesInitWritesOnceAndRefusesSecond(t *testing.T) {
	isolateNeeds(t)
	out, _, err := runApprove(t, "rules", "init", "shop")
	if err != nil {
		t.Fatal(err)
	}
	path := strings.TrimSpace(out)
	want := filepath.Join(os.Getenv("BASHY_HOME"), "shape", "shop", "rules.yaml")
	if path != want {
		t.Fatalf("init path = %q, want %q", path, want)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != exampleRulesYAML {
		t.Fatalf("init content differs from embedded example")
	}
	if _, err := ParseRules(b, path); err != nil {
		t.Fatalf("init content does not parse: %v", err)
	}
	if _, _, err := runApprove(t, "rules", "init", "shop"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("second init = %v, want refusal", err)
	}
	b2, _ := os.ReadFile(path)
	if string(b2) != string(b) {
		t.Fatal("second init overwrote the file")
	}
}

func TestRulesStrictParseErrorSurfaces(t *testing.T) {
	isolateNeeds(t)
	writeRules(t, "shop", "rules: []\nbogus: 1\n")
	for _, args := range [][]string{
		{"rules", "show", "shop"},
		{"rules", "show", "shop", "--json"},
		{"rules", "check", "shop", "--kind", "approval"},
	} {
		_, _, err := runApprove(t, args...)
		if err == nil {
			t.Fatalf("%v: strict parse error not surfaced", args)
		}
		if !strings.Contains(err.Error(), "approve rules") || !strings.Contains(err.Error(), "schema") {
			t.Fatalf("%v: error lacks cause/fix: %v", args, err)
		}
	}
}

func TestRulesCheckNoFileAllowsWithNoRule(t *testing.T) {
	isolateNeeds(t)
	out, _, err := runApprove(t, "rules", "check", "shop", "--kind", "approval", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var v rulesCheckView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if !v.Allowed || v.RuleID != NoRule {
		t.Fatalf("check no file = %+v", v)
	}
	if _, _, err := runApprove(t, "rules", "check", "shop"); err == nil {
		t.Fatal("check without --kind must fail")
	}
}
