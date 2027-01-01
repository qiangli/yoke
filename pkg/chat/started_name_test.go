package chat

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/team"
)

// starterNames are the variables a session is named by, with its instance and
// session claim beside them.
var starterNames = []string{
	"BASHY_AGENT", "BASHY_AGENT_ID", "BASHY_AGENT_BINDING", "WEAVE_AGENT", "BASHY_PRINCIPAL",
	agentlaunch.InstanceEnv, agentlaunch.InstanceUUIDEnv, agentlaunch.InstanceFamilyEnv, agentlaunch.InstanceLabelEnv, agentlaunch.SessionClaimEnv,
}

func asStarter(t *testing.T, name string) {
	t.Helper()
	for _, k := range starterNames {
		t.Setenv(k, name)
	}
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+name)
}

// TestStartedSessionCarriesItsOwnNameOrNone: whatever an agent starts, a
// one-shot, an interactive session or a team session, gets its own name or
// none. The starter's name, instance and session claim do not pass to it.
func TestStartedSessionCarriesItsOwnNameOrNone(t *testing.T) {
	pinChildEnvIsolation(t)
	asStarter(t, "starter")
	child := Launch{Nick: "child", Tool: "claude", ToolName: "claude"}
	ctx := context.Background()
	named := withLaunch(ctx, child)
	for name, c := range map[string]struct {
		env   []string
		named bool
	}{
		"one-shot with a name":            {agentChildEnv(named), true},
		"one-shot without a name":         {agentChildEnv(ctx), false},
		"interactive with a name":         {agentChildEnvFor(named, "", io.Discard), true},
		"interactive, first-party":        {nativeChildEnv("", io.Discard), false},
		"team session with a name":        {ownSeatEnv(agentChildEnv(named), child, SessionOptions{Mode: "session", RoomID: "room-1"}), true},
		"team session without a name":     {ownSeatEnv(agentChildEnv(ctx), Launch{}, SessionOptions{Mode: "session", RoomID: "room-1"}), false},
		"standing session with a name":    {ownSeatEnv(agentChildEnv(named), child, SessionOptions{Mode: "steward"}), true},
		"standing session without a name": {ownSeatEnv(agentChildEnv(ctx), Launch{}, SessionOptions{Mode: "foreman"}), false},
	} {
		for _, k := range starterNames {
			v := envValue(c.env, k)
			if strings.Contains(v, "starter") {
				t.Errorf("%s: %s=%s is the starter's", name, k, v)
			}
		}
		if !c.named {
			// Started by an agent without a name: the one name nothing is held under.
			for k, want := range map[string]string{"BASHY_AGENT": fleet.UnnamedAgent, "BASHY_AGENT_ID": fleet.UnnamedAgent, "BASHY_PRINCIPAL": "dhnt:agent/" + fleet.UnnamedAgent} {
				if v := envValue(c.env, k); v != want || envCount(c.env, k) != 1 {
					t.Errorf("%s: %s=%q (%d entries), want %q once", name, k, v, envCount(c.env, k), want)
				}
			}
			continue
		}
		if id, p := envValue(c.env, "BASHY_AGENT_ID"), envValue(c.env, "BASHY_PRINCIPAL"); id != "child" || p != "dhnt:agent/child" {
			t.Errorf("%s: BASHY_AGENT_ID=%q BASHY_PRINCIPAL=%q, want the child's own name", name, id, p)
		}
		for _, k := range []string{"BASHY_AGENT", "WEAVE_AGENT"} {
			if v := envValue(c.env, k); v != "" && v != "child" {
				t.Errorf("%s: %s=%q is neither the child's name nor empty", name, k, v)
			}
		}
	}
	// The person's name is not a session's name: it passes.
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/kim")
	for name, env := range map[string][]string{"one-shot": agentChildEnv(ctx), "interactive, first-party": nativeChildEnv("", io.Discard)} {
		if got := envValue(env, "BASHY_PRINCIPAL"); got != "dhnt:person/kim" {
			t.Errorf("%s: the person's name did not pass: %q", name, got)
		}
	}
}

// TestStartedAgentSpeaksAndSitsAsItself: agent A holds a seat and starts B.
// What B runs resolves to B, so B's messages name B, and B is not the holder
// of A's seat. A session started without a name is not A either.
func TestStartedAgentSpeaksAndSitsAsItself(t *testing.T) {
	pinChildEnvIsolation(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "team")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles.json"), []byte(`{"roles":{},"assistant":"starter"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	seated := func() bool {
		t.Helper()
		ok, err := team.HoldsSeat("assistant", team.RequestScope{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	asStarter(t, "starter")
	if who := principal.ResolveCaller(); who.Agent != "starter" || !seated() {
		t.Fatalf("the starter is not in its own seat: %+v", who)
	}
	ctx := context.Background()
	named := agentChildEnv(withLaunch(ctx, Launch{Nick: "child", Tool: "claude", ToolName: "claude"}))
	bare := agentChildEnv(ctx)
	become := func(env []string) {
		for _, k := range starterNames {
			t.Setenv(k, envValue(env, k))
		}
	}
	become(named)
	if who := principal.ResolveCaller(); who.Agent != "child" || who.Instance != "" {
		t.Errorf("the started agent resolves to %+v, want child", who)
	}
	if stamp := os.Getenv("BASHY_PRINCIPAL"); stamp != "dhnt:agent/child" {
		t.Errorf("the started agent's messages are stamped %q", stamp)
	}
	if seated() {
		t.Error("the started agent sits in its starter's seat")
	}
	become(bare)
	if who := principal.ResolveCaller(); who.Agent != fleet.UnnamedAgent || who.Person != "" || who.Instance != "" {
		t.Errorf("a session started without a name resolves to %+v, want the agent %s", who, fleet.UnnamedAgent)
	}
	if seated() {
		t.Error("a session started without a name sits in its starter's seat")
	}
}
