package team

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/qiangli/yoke/pkg/fleet"
)

type setupFleetAgent struct {
	name       string
	band       int
	bandSource string
	active     bool
	bench      bool
}

// setupFleetFixture isolates fleet.New() behind setupFleetCatalog so a test
// never reads this host's real tools, models or agents: every agent, model
// and the two fake tools (one that resolves, one that never does) live
// under a fresh temp root with no baseline and no cloud overlay.
func setupFleetFixture(t *testing.T, agents []setupFleetAgent) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "tools", "fakecli.yaml"), "name: fakecli\nkind: cli\ncli:\n  binary: true\n")
	writeFile(t, filepath.Join(root, "tools", "deadcli.yaml"), "name: deadcli\nkind: cli\ncli:\n  binary: /nonexistent-bashy-test-tool-xyz\n")
	var bench []string
	for _, a := range agents {
		tool := "fakecli"
		if !a.active {
			tool = "deadcli"
		}
		model := a.name + "-model"
		modelYAML := fmt.Sprintf("name: %s\nkind: local\n", model)
		if a.band > 0 {
			modelYAML += fmt.Sprintf("band: %d\nband_source: %s\n", a.band, a.bandSource)
		}
		writeFile(t, filepath.Join(root, "models", model+".yaml"), modelYAML)
		writeFile(t, filepath.Join(root, "agents", a.name+".yaml"),
			fmt.Sprintf("agents:\n  - name: %s\n    tool: %s\n    model: %s\n", a.name, tool, model))
		if a.bench {
			bench = append(bench, a.name)
		}
	}
	prev := setupFleetCatalog
	setupFleetCatalog = func(...fleet.Option) *fleet.Catalog {
		return fleet.New(fleet.WithRoot(root), fleet.WithoutCloudOverlay(), fleet.WithBaselineFS(fstest.MapFS{}))
	}
	t.Cleanup(func() { setupFleetCatalog = prev })
	setBench(t, bench)
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// setBench fakes the agent pool's enabled bindings ("the bench"), which
// AssistantCandidates and TeamMemberList read via
// agentpool.DefaultDir()/Inventory (BASHY_HOME/fleet/pool/settings.json).
// Writing that file directly keeps this test from depending on a real
// launcher or `bashy fleet pool bind`.
func setBench(t *testing.T, names []string) {
	t.Helper()
	home := os.Getenv("BASHY_HOME")
	if home == "" {
		t.Fatal("setBench: BASHY_HOME is not set; call fixture(t) first")
	}
	dir := filepath.Join(home, "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString(`{"bindings":[`)
	for i, n := range names {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + n + `"`)
	}
	b.WriteString("]}\n")
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func warningContains(rec SetupRecord, substr string) bool {
	for _, w := range rec.Warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

func seatFor(rec SetupRecord, role string) (SetupSeat, bool) {
	for _, s := range rec.Seats {
		if s.Role == role {
			return s, true
		}
	}
	return SetupSeat{}, false
}

func TestSetupPreviewFullFleet(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "top-l5", band: 5, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "mid-l4", band: 4, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "low-l2", band: 2, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	if rec.Status != StatusPreview || rec.PlanID == "" {
		t.Fatalf("unexpected record: %+v", rec)
	}
	super, ok := seatFor(rec, "supervisor")
	if !ok || super.Member != "top-l5" || super.Action != ActionApply || super.Source != SourceShipped {
		t.Fatalf("supervisor: %+v", super)
	}
	mgr, ok := seatFor(rec, "manager")
	if !ok || mgr.Member != "mid-l4" || mgr.Action != ActionApply {
		t.Fatalf("manager: %+v", mgr)
	}
	builder, ok := seatFor(rec, "builder")
	if !ok || builder.Member != "low-l2" || builder.Action != ActionApply {
		t.Fatalf("builder: %+v", builder)
	}
	if warningContains(rec, "weak oversight") || warningContains(rec, "planning errors") || warningContains(rec, "lost independent review") {
		t.Fatalf("unexpected fallback warnings with a well-stocked fleet: %v", rec.Warnings)
	}
	steward, ok := seatFor(rec, "steward")
	if !ok || steward.Member != "top-l5" || steward.Action != ActionAdvise {
		t.Fatalf("steward: %+v", steward)
	}
	if !strings.Contains(strings.Join(rec.NextSteps, "\n"), "steward claim") {
		t.Fatalf("steward advice missing the human claim step: %v", rec.NextSteps)
	}
	assistant, ok := seatFor(rec, "assistant")
	if !ok || assistant.Member == "" || assistant.Action != ActionApply {
		t.Fatalf("assistant: %+v", assistant)
	}
	if len(rec.Evidence) == 0 {
		t.Fatal("expected local evidence entries")
	}
}

func TestSetupPreviewSingleAgentFleetReuses(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"supervisor", "manager", "builder"} {
		s, ok := seatFor(rec, role)
		if !ok || s.Member != "solo" || s.Action != ActionApply {
			t.Fatalf("%s: %+v", role, s)
		}
	}
	if !warningContains(rec, "lost independent review") {
		t.Fatalf("expected a lost-independent-review warning for a sole member, got: %v", rec.Warnings)
	}
}

func TestSetupPreviewUnknownLevelAgent(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "mystery", band: 0, active: true, bench: true},
	})
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	super, ok := seatFor(rec, "supervisor")
	if !ok || super.Member != "mystery" || super.Source != SourceUnknown || super.Level != nil {
		t.Fatalf("supervisor: %+v", super)
	}
	if !strings.Contains(super.Reason, "level unknown") {
		t.Fatalf("expected the supervisor seat to explain its level is unknown, got reason: %q", super.Reason)
	}
}

func TestSetupPreviewL3OnlyFleetFallsBackWithDistinctSeats(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "coder-a", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
		{name: "coder-b", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	super, _ := seatFor(rec, "supervisor")
	mgr, _ := seatFor(rec, "manager")
	builder, _ := seatFor(rec, "builder")
	if super.Member == mgr.Member {
		t.Fatalf("expected distinct supervisor/manager with two candidates, got both %q", super.Member)
	}
	if builder.Action != ActionApply || builder.Level == nil || *builder.Level != 3 {
		t.Fatalf("builder should have a clean in-range match: %+v", builder)
	}
	if !warningContains(rec, "weak oversight") {
		t.Fatalf("expected a weak-oversight warning for the L3-only fleet, got: %v", rec.Warnings)
	}
	if !warningContains(rec, "planning errors") {
		t.Fatalf("expected a planning-errors warning for the L3-only fleet, got: %v", rec.Warnings)
	}
}

func TestSetupPreviewNoActiveMemberLeavesSeatsVacant(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "offline", band: 5, bandSource: fleet.BandOperator, active: false},
	})
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"supervisor", "manager", "builder"} {
		s, ok := seatFor(rec, role)
		if !ok || s.Action != ActionVacant || s.Member != "" {
			t.Fatalf("%s should be vacant: %+v", role, s)
		}
	}
	if !warningContains(rec, "agent verify") {
		t.Fatalf("expected a warning pointing at `bashy agent verify`, got: %v", rec.Warnings)
	}
}

func TestSetupPreviewEmptyFleet(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, nil)
	rec, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Seats) == 0 {
		t.Fatal("expected vacant seats even with an empty fleet")
	}
	for _, s := range rec.Seats {
		if s.Action == ActionApply {
			t.Fatalf("no seat should be apply-able with an empty fleet: %+v", s)
		}
	}
}

func TestSetupPreviewCLIJSON(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	out := run(t, "setup", "--json")
	if !strings.Contains(out, `"version":"`+SetupSchema+`"`) {
		t.Fatalf("expected the schema version in JSON output, got: %s", out)
	}
	if !strings.Contains(out, `"plan_id":"plan-`) {
		t.Fatalf("expected a plan_id, got: %s", out)
	}
}
