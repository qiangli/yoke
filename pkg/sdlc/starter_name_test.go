package sdlc

import (
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/chat"
)

// TestBackgroundStartDropsTheStarterName: a background run carries its own
// name, or the one name of a session an agent started without one, and
// nothing of the session that starts it.
func TestBackgroundStartDropsTheStarterName(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	base := []string{"PATH=/bin", "BASHY_AGENT=starter", "BASHY_AGENT_ID=starter", "WEAVE_AGENT=starter", "WEAVE_CONDUCTOR=starter",
		"BASHY_PRINCIPAL=dhnt:agent/starter", "BASHY_INSTANCE=starter", "BASHY_SESSION_CLAIM=starter"}
	for name, c := range map[string]struct {
		r    chat.Result
		want string
	}{
		"with a name":    {chat.Result{Nick: "007", Agent: "claude"}, "007"},
		"without a name": {chat.Result{Nick: "claude", Agent: "claude"}, "unnamed-agent"},
	} {
		env := backgroundSupervisorEnv(base, c.r)
		for _, kv := range env {
			if strings.Contains(kv, "starter") {
				t.Errorf("%s: %s is the starter's", name, kv)
			}
		}
		if !slices.Contains(env, "BASHY_AGENT_ID="+c.want) || !slices.Contains(env, "BASHY_PRINCIPAL=dhnt:agent/"+c.want) {
			t.Errorf("%s: not named %s: %v", name, c.want, env)
		}
	}
	// The person starts it without a name: nothing is added.
	for _, kv := range backgroundSupervisorEnv([]string{"PATH=/bin"}, chat.Result{Nick: "claude", Agent: "claude"}) {
		if strings.HasPrefix(kv, "BASHY_AGENT") || strings.HasPrefix(kv, "BASHY_PRINCIPAL=") {
			t.Errorf("a person's bare start named the run: %s", kv)
		}
	}
}
