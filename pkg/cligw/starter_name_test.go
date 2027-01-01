package cligw

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentlaunch"
)

// TestEveryOtherStartDropsTheStarterName: a gateway worker carries its own
// name, or the one name of a session an agent started without one, and
// nothing of the session that starts it.
func TestEveryOtherStartDropsTheStarterName(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	parent := []string{"PATH=/bin", "BASHY_AGENT=door", "BASHY_AGENT_ID=door", "WEAVE_AGENT=door", "WEAVE_CONDUCTOR=door",
		"BASHY_PRINCIPAL=dhnt:agent/door", "BASHY_INSTANCE=door", "BASHY_INSTANCE_UUID=door", "BASHY_SESSION_CLAIM=door"}
	for name, c := range map[string]struct {
		l    agentlaunch.Launch
		want string
	}{
		"with a name":    {agentlaunch.Launch{Nick: "worker", Tool: "codex", ToolName: "codex"}, "worker"},
		"without a name": {agentlaunch.Launch{Nick: "codex", Tool: "codex", ToolName: "codex"}, "unnamed-agent"},
	} {
		env := workerEnv(parent, c.l)
		id, urn := "", ""
		for _, kv := range env {
			if strings.HasSuffix(kv, "=door") || strings.HasSuffix(kv, "/door") {
				t.Errorf("%s: %s is the starter's", name, kv)
			}
			if v, ok := strings.CutPrefix(kv, "BASHY_AGENT_ID="); ok {
				id = v
			}
			if v, ok := strings.CutPrefix(kv, "BASHY_PRINCIPAL="); ok {
				urn = v
			}
		}
		if id != c.want || urn != "dhnt:agent/"+c.want {
			t.Errorf("%s: BASHY_AGENT_ID=%q BASHY_PRINCIPAL=%q, want %s", name, id, urn, c.want)
		}
	}
}
