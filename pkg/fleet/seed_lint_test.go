package fleet

import (
	"strings"
	"testing"
)

// TestSeedLint is the curation rule for the compiled-in fleet (plan §E): a
// non-retired agent seed is L3 or better (or an explicitly curated Kimi L2
// binding, or the opencode-free zero-cost floor) and binds a curated tool and model,
// meaning one that is built in, not retired and not hidden. Anything outside
// that list is a retired built-in for one release, then a custom definition
// in bashy's examples/fleet. bashy's scripts/check-seed-bands.sh runs this
// test at release time.
func TestSeedLint(t *testing.T) {
	for _, k := range []string{"BASHY_FLEET_SEEDS", "BASHY_TOOLS_PATH", "BASHY_MODELS_PATH", "BASHY_AGENTS_PATH"} {
		t.Setenv(k, "")
	}
	cat := New(WithBaselineFS(baselineFS), WithoutLocalStore(), WithoutCloudOverlay())
	agents, errs := cat.Agents()
	for _, err := range errs {
		t.Errorf("seed parse: %v", err)
	}
	var bad []string
	for _, a := range agents {
		if a.IsRetired() {
			continue
		}
		var why []string
		tool, ok := cat.Tool(a.Tool)
		switch {
		case !ok:
			why = append(why, "tool "+a.Tool+" is not built in")
		case tool.IsRetired():
			why = append(why, "tool "+a.Tool+" is retired")
		case tool.Hidden:
			why = append(why, "tool "+a.Tool+" is hidden")
		}
		band := a.Band
		if a.Model != "" {
			m, ok := cat.Model(a.Model)
			switch {
			case !ok:
				why = append(why, "model "+a.Model+" is not built in")
			case m.IsRetired():
				why = append(why, "model "+a.Model+" is retired")
			}
			if band == 0 {
				band = m.Band
			}
		}
		// Sprint 443 restores these operator-curated Moonshot seats at their
		// declared L2 band; Sprint 671 adds kimi-k3.1-pro, the newest K3-series
		// model, on the same terms. Other low-band seeds remain outside the 1.0
		// list.
		kimiL2 := false
		if a.Tool == "ycode" || a.Tool == "opencode" {
			switch a.Model {
			case "kimi-k2.6", "kimi-k2.7-code", "kimi-k2.7-code-highspeed", "kimi-k3", "kimi-k3.1-pro":
				kimiL2 = band == 2
			}
		}
		// The zero-cost floor (owner 2026-12-01): one curated binding on a
		// vendor-funded free model, so a person with no subscription still has a
		// working agent. Low band on purpose: the router never prefers it over a
		// paid L3+ agent.
		freeFloor := a.Name == "opencode-free" && a.Tool == "opencode"
		if m, ok := cat.Model(a.Model); freeFloor && (!ok || m.BillingMode() != BillingFree || m.Kind == ModelKindLocal) {
			freeFloor = false
		}
		if band < 3 && !kimiL2 && !freeFloor {
			why = append(why, "band below L3")
		}
		if len(why) > 0 {
			bad = append(bad, a.Name+": "+strings.Join(why, ", "))
		}
	}
	if len(bad) > 0 {
		t.Errorf("%d agent seed(s) break the curation rule (retire them or fix the binding):\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
}

// TestSeedLintToolsDeclareIntegration: every curated built-in tool says where
// it reads skills and instructions, so `bashy skill export bashy --tool X`
// works for it exactly as for a custom tool.
func TestSeedLintToolsDeclareIntegration(t *testing.T) {
	t.Setenv("BASHY_FLEET_SEEDS", "")
	t.Setenv("BASHY_TOOLS_PATH", "")
	cat := New(WithBaselineFS(baselineFS), WithoutLocalStore(), WithoutCloudOverlay())
	tools, _ := cat.Tools(true)
	for _, tl := range tools {
		if tl.IsRetired() || tl.Hidden {
			continue
		}
		if !tl.Integrated() {
			t.Errorf("curated tool %s declares no integration: block (skills roots / instruction files)", tl.Name)
		}
	}
}
