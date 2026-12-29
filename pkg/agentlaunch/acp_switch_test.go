package agentlaunch

import (
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

func TestACPEnabledFor(t *testing.T) {
	plain := fleet.ToolLaunch{Exec: "t {prompt}"}
	speaks := fleet.ToolLaunch{Exec: "t {prompt}", ACPExec: "t acp"}
	proven := fleet.ToolLaunch{Exec: "t {prompt}", ACPExec: "t acp", ACPDefault: true}
	only := fleet.ToolLaunch{ACPExec: "t acp"}
	for _, tc := range []struct {
		name string
		l    fleet.ToolLaunch
		env  string
		want bool
	}{
		{"no ACP command", plain, "1", false},
		{"speaks ACP, not proven", speaks, "", false},
		{"speaks ACP, switched on here", speaks, "1", true},
		{"proven", proven, "", true},
		{"proven, switched off here", proven, "0", false},
		{"nothing but ACP", only, "", true},
		{"nothing but ACP, switched off here", only, "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(ACPEnv, tc.env)
			if got := ACPEnabledFor(tc.l); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
