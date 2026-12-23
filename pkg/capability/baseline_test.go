package capability

import (
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

// Every shipped vendor command says what it does and is found by its tag: a
// tag that does not resolve hides it from selection, and the Bash# tool fence
// refuses a whole tool for one command that declares no effects.
func TestBaselineToolCommandsAreRoutable(t *testing.T) {
	fleettest.Ring(t)
	tools, err := fleet.New().Tools(false)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range tools {
		for _, c := range tool.Commands {
			seen++
			if len(c.Effects) == 0 {
				t.Errorf("%s:%s declares no effects", tool.Name, c.Name)
			}
			if _, ok := ParseCapability(c.Capability); c.Capability != "" && !ok {
				t.Errorf("%s:%s: capability %q does not resolve", tool.Name, c.Name, c.Capability)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no shipped tool commands")
	}
}
