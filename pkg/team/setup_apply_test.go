package team

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

func applyFullFleet(t *testing.T) (string, SetupRecord) {
	t.Helper()
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "top-l5", band: 5, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "mid-l4", band: 4, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "low-l2", band: 2, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	actor := caller{name: "test-owner", person: true}
	rec, err := ApplySetup(actor, preview.PlanID)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return path, rec
}

func TestSetupApplyCreatesChainAndAssistant(t *testing.T) {
	path, rec := applyFullFleet(t)
	if rec.Status != StatusApplied || rec.UndoID == "" {
		t.Fatalf("unexpected apply result: %+v", rec)
	}
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Roles["supervisor"].Holder != "top-l5" || r.Roles["supervisor"].ReportsTo != "steward" {
		t.Fatalf("supervisor: %+v", r.Roles["supervisor"])
	}
	if r.Roles["manager"].Holder != "mid-l4" || r.Roles["manager"].ReportsTo != "supervisor" {
		t.Fatalf("manager: %+v", r.Roles["manager"])
	}
	if r.Roles["builder"].Holder != "low-l2" || r.Roles["builder"].ReportsTo != "manager" {
		t.Fatalf("builder: %+v", r.Roles["builder"])
	}
	if r.Assistant == "" {
		t.Fatal("expected an assistant to be seated")
	}
	if len(r.SetupUndo) != 1 || r.SetupUndo[0].ID != rec.UndoID {
		t.Fatalf("expected exactly one undo record: %+v", r.SetupUndo)
	}
}

func TestSetupApplyIsIdempotent(t *testing.T) {
	path, rec := applyFullFleet(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	before := len(r.SetupUndo)

	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	if preview.PlanID != rec.PlanID {
		t.Fatalf("expected the same plan after applying it: %s vs %s", preview.PlanID, rec.PlanID)
	}
	actor := caller{name: "test-owner", person: true}
	again, err := ApplySetup(actor, preview.PlanID)
	if err != nil {
		t.Fatalf("repeated apply: %v", err)
	}
	if again.Status != StatusUnchanged || again.UndoID != "" {
		t.Fatalf("expected an unchanged, no-op repeat apply: %+v", again)
	}
	r, err = load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.SetupUndo) != before {
		t.Fatalf("repeated apply should not add another undo record: before=%d after=%d", before, len(r.SetupUndo))
	}
}

func TestSetupApplyStalePlanIDRefused(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	var before []byte
	if data, err := os.ReadFile(path); err == nil {
		before = data
	}
	actor := caller{name: "test-owner", person: true}
	_, err := ApplySetup(actor, "plan-0000000000000000")
	if err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected a stale-plan refusal, got: %v", err)
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("a refused apply must not write the store")
	}
}

func sameOrAbsent(t *testing.T, path string, before []byte) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) && len(before) == 0 {
		return true
	}
	if err != nil {
		return false
	}
	return string(data) == string(before)
}

func TestSetupApplyUnauthorizedActorRefusedWithoutWrites(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	path, err := storePath()
	if err != nil {
		t.Fatal(err)
	}
	var before []byte
	if data, err := os.ReadFile(path); err == nil {
		before = data
	}
	actor := caller{name: "random-agent"} // not a person, holds nothing
	_, err = ApplySetup(actor, preview.PlanID)
	if err == nil {
		t.Fatal("expected an authorization refusal")
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("a refused apply must not write the store")
	}
}

func TestSetupApplyPartialFailureStillRecordsUndoForWhatSucceeded(t *testing.T) {
	path, _ := applyFullFleetWithFailingAssistant(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Roles["supervisor"].Holder != "top-l5" || r.Roles["manager"].Holder != "mid-l4" || r.Roles["builder"].Holder != "low-l2" {
		t.Fatalf("the three roles should have been applied despite the assistant failure: %+v", r.Roles)
	}
	if r.Assistant != "" {
		t.Fatalf("the assistant seat must stay untouched after a failed assign: %q", r.Assistant)
	}
	if len(r.SetupUndo) != 1 {
		t.Fatalf("expected one undo record covering the partial apply: %+v", r.SetupUndo)
	}
	if r.SetupUndo[0].AssistantTouched {
		t.Fatal("a failed assistant assign must not be recorded as touched")
	}
}

func applyFullFleetWithFailingAssistant(t *testing.T) (string, SetupRecord) {
	t.Helper()
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "top-l5", band: 5, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "mid-l4", band: 4, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "low-l2", band: 2, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	prevAssign := assignAssistantFn
	assignAssistantFn = func(owner, name string) (AssistantCandidate, error) {
		return AssistantCandidate{}, fmt.Errorf("injected failure")
	}
	t.Cleanup(func() { assignAssistantFn = prevAssign })

	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	actor := caller{name: "test-owner", person: true}
	rec, err := ApplySetup(actor, preview.PlanID)
	if err == nil {
		t.Fatal("expected the apply to report the injected assistant failure")
	}
	if rec.Status != StatusPartial {
		t.Fatalf("expected a partial status, got %q", rec.Status)
	}
	return path, rec
}

func TestSetupUndoRestoresFreshlyCreatedRolesAndAssistant(t *testing.T) {
	path, rec := applyFullFleet(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	priorAssistant := r.Assistant

	actor := caller{name: "test-owner", person: true}
	undone, err := UndoSetup(actor, rec.UndoID)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undone.Status != StatusUndone {
		t.Fatalf("unexpected undo status: %+v", undone)
	}
	r, err = load(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"supervisor", "manager", "builder"} {
		if _, exists := r.Roles[role]; exists {
			t.Fatalf("%s should have been removed by undo (it did not exist before apply): %+v", role, r.Roles[role])
		}
	}
	if r.Assistant != priorAssistant {
		// priorAssistant was "" (vacant) before the apply in applyFullFleet.
		t.Fatalf("assistant should be restored to %q, got %q", priorAssistant, r.Assistant)
	}
}

func TestSetupUndoRejectsReuse(t *testing.T) {
	_, rec := applyFullFleet(t)
	actor := caller{name: "test-owner", person: true}
	if _, err := UndoSetup(actor, rec.UndoID); err != nil {
		t.Fatalf("first undo: %v", err)
	}
	if _, err := UndoSetup(actor, rec.UndoID); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Fatalf("expected an already-used refusal on replay, got: %v", err)
	}
}

func TestSetupUndoSkipsManuallyChangedRole(t *testing.T) {
	path, rec := applyFullFleet(t)
	setupFleetFixtureAddAgent(t, "outsider")
	run(t, "assign", "manager", "--to", "outsider", "--json")

	actor := caller{name: "test-owner", person: true}
	undone, err := UndoSetup(actor, rec.UndoID)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undone.Status != StatusPartial {
		t.Fatalf("expected a partial undo, got %+v", undone)
	}
	if !warningContains(undone, "manager") {
		t.Fatalf("expected a warning naming the skipped manager role: %v", undone.Warnings)
	}
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Roles["manager"].Holder != "outsider" {
		t.Fatalf("the manually changed manager role must be left alone: %+v", r.Roles["manager"])
	}
	if _, exists := r.Roles["supervisor"]; exists {
		t.Fatal("supervisor (untouched since apply) should still have been undone")
	}
}

func TestSetupUndoRefusesWhenDependentRoleAdded(t *testing.T) {
	path, rec := applyFullFleet(t)
	run(t, "add", "helper", "--reports-to", "builder", "--json")

	actor := caller{name: "test-owner", person: true}
	undone, err := UndoSetup(actor, rec.UndoID)
	if err != nil {
		t.Fatalf("undo: %v", err)
	}
	if undone.Status != StatusPartial {
		t.Fatalf("expected a partial undo, got %+v", undone)
	}
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := r.Roles["builder"]; !exists {
		t.Fatal("builder must be left alone: removing it would orphan the role added under it")
	}
	if r.Roles["helper"].ReportsTo != "builder" {
		t.Fatalf("the independently added helper role must be untouched: %+v", r.Roles["helper"])
	}
}

// setupFleetFixtureAddAgent adds one more active, L3 agent to whatever
// fleet fixture is already wired, for tests that need an "outsider" member
// not in the original proposal.
func setupFleetFixtureAddAgent(t *testing.T, name string) {
	t.Helper()
	cat := setupFleetCatalog()
	root := cat.Root()
	writeFile(t, filepath.Join(root, "models", name+"-model.yaml"), fmt.Sprintf("name: %s-model\nkind: local\nband: 3\nband_source: %s\n", name, fleet.BandDeclared))
	writeFile(t, filepath.Join(root, "agents", name+".yaml"), fmt.Sprintf("agents:\n  - name: %s\n    tool: fakecli\n    model: %s-model\n", name, name))
}
