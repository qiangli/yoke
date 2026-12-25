package agentlaunch

import (
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// An agent started by another agent carries its own identity only: with the
// launcher's marks on it, bashy took a zcode member for the claude session
// that leased it and refused its commands (Sprint 975).
func TestPrincipalEnvDropsLaunchersMarks(t *testing.T) {
	base := []string{"PATH=/bin", "CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CONFIG_DIR=/c", "CLAUDE_PID=1",
		"CLAUDE_CODE_SESSION_ID=s", "CLAUDE_CODE_CHILD_SESSION=1", "CLAUDE_CODE_MESSAGING_SOCKET=/s", "CLAUDE_CODE_EXECPATH=/x"}
	for _, name := range fleet.MarkerEnvs() {
		base = append(base, name+"=1")
	}
	got := PrincipalEnv(base, Launch{Nick: "zcode-glm-5.3", Tool: "zcode", ToolName: "zcode"})
	for i, kv := range base {
		if keep := i < 3; slices.Contains(got, kv) != keep {
			t.Errorf("%s: kept %v, want %v", kv, !keep, keep)
		}
	}
	if !slices.Contains(got, "BASHY_AGENT_ID=zcode-glm-5.3") {
		t.Error("no identity of its own")
	}
}
