package team

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

func TestSetupPersonCommandRefusesAndPreviewRemainsAvailable(t *testing.T) {
	path := fixture(t)
	setupFleetFixture(t, []setupFleetAgent{{name: "solo", band: 3, bandSource: "declared", active: true}})
	fakeSetupPerson(t)
	before, _ := os.ReadFile(path)
	for _, tc := range []struct {
		name  string
		proof bus.ProvenCaller
		err   error
		mcp   bool
	}{
		{name: "agent", proof: bus.ProvenCaller{Tool: "agent"}},
		{name: "service", err: errors.New("service")},
		{name: "mcp", proof: bus.ProvenCaller{Person: true}, mcp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupProveCaller = func() (bus.ProvenCaller, error) { return tc.proof, tc.err }
			setupMCPAncestor = func() bool { return tc.mcp }
			for _, args := range [][]string{{"setup", "--apply", "--plan-id", "plan"}, {"setup", "--undo", "id", "--apply"}, {"setup", "--benchmark", "solo", "--apply", "--plan-id", "plan"}} {
				for _, jsonFlag := range []bool{false, true} {
					a := append([]string{}, args...)
					if jsonFlag {
						a = append(a, "--json")
					}
					if _, err := invoke(a...); err == nil {
						t.Fatalf("accepted %v", a)
					}
					if !sameOrAbsent(t, path, before) {
						t.Fatal("refusal wrote roles")
					}
				}
			}
			output, err := invoke("setup", "--json")
			if err != nil || !json.Valid([]byte(output)) {
				t.Fatalf("preview: %v %s", err, output)
			}
		})
	}
}

func TestSetupUndoRejectsAgentBeforeWrite(t *testing.T) {
	path, rec := applyFullFleet(t)
	before := read(t, path)
	if _, err := UndoSetup(caller{name: "agent"}, rec.UndoID); err == nil {
		t.Fatal("agent undo accepted")
	}
	if !sameOrAbsent(t, path, before) {
		t.Fatal("denied undo wrote roles")
	}
}
