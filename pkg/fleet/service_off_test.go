package fleet

import (
	"testing"

	"github.com/qiangli/yoke/pkg/assetring"
)

// "Off" said by a person stays on record, also for a unit that is off by default.
func TestServiceOffIsRecorded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FLEET_DIR", home+"/fleet")
	t.Setenv("BASHY_SERVICES_DIR", home+"/services")
	for range 2 {
		cmd := NewServiceCmd()
		cmd.SetArgs([]string{"disable", "schedule"})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if unit, ok := New().Service("schedule"); !ok || unit.Enabled || unit.Ring != assetring.RingLocal {
			t.Fatalf("after disable: %v, enabled %v, ring %v", ok, unit.Enabled, unit.Ring)
		}
	}
	if err := New().SetServiceEnabled(t.Context(), "schedule", true); err != nil {
		t.Fatal(err)
	}
	if unit, _ := New().Service("schedule"); !unit.Enabled {
		t.Fatal("a recorded off cannot be turned on again")
	}
}
