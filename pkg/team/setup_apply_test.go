package team

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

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
	if preview.PlanID == rec.PlanID {
		t.Fatal("post-apply state must produce a different plan")
	}
	actor := caller{name: "test-owner", person: true}
	again, err := ApplySetup(actor, rec.PlanID)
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

func TestSetupApplySaveFailureLeavesRosterUnchanged(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true}})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	old := setupSave
	setupSave = func(string, roster) error { return fmt.Errorf("injected save failure") }
	t.Cleanup(func() { setupSave = old })
	if _, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID); err == nil {
		t.Fatal("expected save failure")
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("failed apply changed roster")
	}
}

func TestSetupApplyMutationFailureLeavesRosterUnchanged(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true}})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	old := setupMutation
	calls := 0
	setupMutation = func(r *roster, now time.Time, m mutation) error {
		calls++
		if calls == 2 {
			return fmt.Errorf("injected mutation failure")
		}
		return old(r, now, m)
	}
	t.Cleanup(func() { setupMutation = old })
	if _, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID); err == nil {
		t.Fatal("expected mutation failure")
	}
	if calls != 2 || !sameOrAbsent(t, path, before) {
		t.Fatal("failed apply changed roster")
	}
}

func TestSetupUndoSaveFailureLeavesRosterAndRecordUnchanged(t *testing.T) {
	path, rec := applyFullFleet(t)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	old := setupSave
	setupSave = func(string, roster) error { return fmt.Errorf("injected save failure") }
	if _, err := UndoSetup(caller{name: "test-owner", person: true}, rec.UndoID); err == nil {
		t.Fatal("expected save failure")
	}
	setupSave = old
	if !sameOrAbsent(t, path, before) {
		t.Fatal("failed undo changed roster")
	}
	if _, err := UndoSetup(caller{name: "test-owner", person: true}, rec.UndoID); err != nil {
		t.Fatal(err)
	}
}

func TestSetupUndoRestoresFreshlyCreatedRolesAndAssistant(t *testing.T) {
	path, rec := applyFullFleet(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	priorAssistant := ""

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

func TestSetupUndoRestoresPriorAssistant(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{
		{name: "top-l5", band: 5, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "mid-l4", band: 4, bandSource: fleet.BandOperator, active: true, bench: true},
		{name: "low-l2", band: 2, bandSource: fleet.BandDeclared, active: true, bench: true},
	})
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Assistant = "former"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	actor := caller{name: "test-owner", person: true}
	applied, err := ApplySetup(actor, preview.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSetup(actor, applied.UndoID); err != nil {
		t.Fatal(err)
	}
	r, err = load(path)
	if err != nil {
		t.Fatal(err)
	}
	if r.Assistant != "former" {
		t.Fatalf("prior assistant not restored: %q", r.Assistant)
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
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSetup(actor, rec.UndoID); err == nil {
		t.Fatal("expected conflict")
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("conflicted undo changed roster")
	}
}

func TestSetupUndoRefusesWhenDependentRoleAdded(t *testing.T) {
	path, rec := applyFullFleet(t)
	run(t, "add", "helper", "--reports-to", "builder", "--json")

	actor := caller{name: "test-owner", person: true}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UndoSetup(actor, rec.UndoID); err == nil {
		t.Fatal("expected dependent conflict")
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("conflicted undo changed roster")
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

func TestSetupPlanRejectsChangedPriorRole(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true}})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	r.Roles["builder"] = Role{Label: "builder", Scope: "host", ReportsTo: "steward", Holder: "former"}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if _, err := ApplySetup(caller{name: "owner", person: true}, preview.PlanID); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected stale: %v", err)
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("stale apply wrote state")
	}
}

func TestSetupRepeatRejectsChangedRoleProperties(t *testing.T) {
	path, rec := applyFullFleet(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	role := r.Roles["builder"]
	budget := int32(17)
	role.Budget = &budget
	r.Roles["builder"] = role
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySetup(caller{name: "owner", person: true}, rec.PlanID); err == nil {
		t.Fatal("changed result accepted")
	}
}

func TestSetupPlanBindsModel(t *testing.T) {
	fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: fleet.BandDeclared, active: true, bench: true}})
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	root := setupFleetCatalog().Root()
	writeFile(t, filepath.Join(root, "models", "changed-model.yaml"), "name: changed-model\nkind: local\nband: 3\nband_source: declared\n")
	writeFile(t, filepath.Join(root, "agents", "solo.yaml"), "agents:\n  - name: solo\n    tool: fakecli\n    model: changed-model\n")
	if _, err := ApplySetup(caller{name: "owner", person: true}, preview.PlanID); err == nil {
		t.Fatal("changed binding accepted")
	}
}

func TestSetupRejectsIncompatibleFlags(t *testing.T) {
	fixture(t)
	for _, args := range [][]string{
		{"setup", "--undo", "x", "--benchmark", "a", "--apply"},
		{"setup", "--benchmark", "a", "--leaderboard", "file"},
		{"setup", "--undo", "x", "--apply", "--plan-id", "p"},
		{"setup", "--plan-id", "p"},
	} {
		for _, json := range []bool{false, true} {
			a := append([]string{}, args...)
			if json {
				a = append(a, "--json")
			}
			if _, err := invoke(a...); err == nil || !strings.Contains(err.Error(), "incompatible") {
				t.Fatalf("%v: %v", a, err)
			}
		}
	}
}

func TestSetupFreshUnchangedAndEmptyDoNotWrite(t *testing.T) {
	t.Run("fresh", func(t *testing.T) {
		path, _ := applyFullFleet(t)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := PreviewSetup()
		if err != nil {
			t.Fatal(err)
		}
		rec, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID)
		if err != nil || rec.Status != StatusUnchanged || rec.UndoID != "" {
			t.Fatalf("fresh apply: %+v %v", rec, err)
		}
		if !sameOrAbsent(t, path, before) {
			t.Fatal("unchanged apply wrote roster")
		}
	})
	t.Run("empty", func(t *testing.T) {
		path := fixture(t)
		setupFleetFixture(t, nil)
		before, _ := os.ReadFile(path)
		preview, err := PreviewSetup()
		if err != nil {
			t.Fatal(err)
		}
		rec, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID)
		if err != nil || rec.Status != StatusUnchanged || rec.UndoID != "" {
			t.Fatalf("empty apply: %+v %v", rec, err)
		}
		if !sameOrAbsent(t, path, before) {
			t.Fatal("empty apply wrote roster")
		}
	})
}

func TestSetupReplacementWarningsAndSubset(t *testing.T) {
	path, _ := applyFullFleet(t)
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	role := r.Roles["builder"]
	budget := int32(17)
	role.Budget = &budget
	role.Holder = "former"
	role.Scope = "other"
	role.ReportsTo = "supervisor"
	r.Roles["builder"] = role
	r.Assistant = "former-assistant"
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	preview, err := PreviewSetup()
	if err != nil {
		t.Fatal(err)
	}
	warnings := strings.Join(preview.Warnings, " ")
	for _, want := range []string{"builder", "former", "scope", "parent", "assistant", "former-assistant"} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warning missing %q: %s", want, warnings)
		}
	}
	var text bytes.Buffer
	renderSetup(&text, preview)
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"former", "former-assistant", "scope", "parent"} {
		if !strings.Contains(text.String(), want) || !strings.Contains(string(encoded), want) {
			t.Errorf("missing %q in text or JSON", want)
		}
	}
	beforeSupervisor := r.Roles["supervisor"]
	applied, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	after, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after.Roles["supervisor"], beforeSupervisor) {
		t.Fatal("changed correct supervisor")
	}
	if after.Roles["builder"].Budget == nil || *after.Roles["builder"].Budget != budget {
		t.Fatal("lost unrelated role property")
	}
	u := after.SetupUndo[len(after.SetupUndo)-1]
	for _, label := range u.Touched {
		if label == "supervisor" || label == "manager" {
			t.Fatalf("touched correct role %s", label)
		}
	}
	if _, err := ApplySetup(caller{name: "test-owner", person: true}, preview.PlanID); err != nil {
		t.Fatalf("repeat: %v", err)
	}
	if _, err := UndoSetup(caller{name: "test-owner", person: true}, applied.UndoID); err != nil {
		t.Fatal(err)
	}
	restored, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Roles["builder"], role) {
		t.Fatal("undo did not restore role")
	}
}

func TestSetupUndoPreexistingOutsideDependents(t *testing.T) {
	for _, seat := range []string{"manager", "supervisor"} {
		for _, scenario := range []string{"unchanged", "new", "changed", "moved", "removed", "legacy"} {
			t.Run(seat+"/"+scenario, func(t *testing.T) {
				path, _ := applyFullFleet(t)
				r, err := load(path)
				if err != nil {
					t.Fatal(err)
				}
				prior := r.Roles[seat]
				prior.Holder = "former"
				r.Roles[seat] = prior
				custom := Role{Label: "custom-child", Scope: "host", ReportsTo: seat}
				r.Roles[custom.Label] = custom
				if err := save(path, r); err != nil {
					t.Fatal(err)
				}
				preview, err := PreviewSetup()
				if err != nil {
					t.Fatal(err)
				}
				actor := caller{name: "test-owner", person: true}
				applied, err := ApplySetup(actor, preview.PlanID)
				if err != nil {
					t.Fatal(err)
				}
				r, err = load(path)
				if err != nil {
					t.Fatal(err)
				}
				u := &r.SetupUndo[len(r.SetupUndo)-1]
				if len(u.Touched) != 1 || u.Touched[0] != seat {
					t.Fatalf("touched: %v", u.Touched)
				}
				switch scenario {
				case "new":
					r.Roles["new-child"] = Role{Label: "new-child", Scope: "host", ReportsTo: seat}
				case "changed":
					custom.Holder = "changed"
					r.Roles[custom.Label] = custom
				case "moved":
					custom.ReportsTo = "steward"
					r.Roles[custom.Label] = custom
				case "removed":
					delete(r.Roles, custom.Label)
				case "legacy":
					u.OutsideDependencies = nil
				}
				if scenario != "unchanged" {
					if err := save(path, r); err != nil {
						t.Fatal(err)
					}
				}
				before, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				_, err = UndoSetup(actor, applied.UndoID)
				if scenario != "unchanged" {
					if err == nil {
						t.Fatal("expected dependent conflict")
					}
					if !sameOrAbsent(t, path, before) {
						t.Fatal("refused undo wrote roster")
					}
					return
				}
				if err != nil {
					t.Fatalf("undo: %v", err)
				}
				restored, err := load(path)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(restored.Roles[seat], prior) || !reflect.DeepEqual(restored.Roles[custom.Label], custom) {
					t.Fatal("undo did not preserve roles")
				}
				child := "builder"
				if seat == "supervisor" {
					child = "manager"
				}
				if !reflect.DeepEqual(restored.Roles[child], r.Roles[child]) {
					t.Fatalf("changed child %s", child)
				}
			})
		}
	}
}
