package agentlaunch

import (
	"os"
	"os/exec"
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/principal"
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

func TestLaunchedAgentAndChildKeepOwnName(t *testing.T) {
	name := os.Getenv("TEST_GATEWAY_LAUNCH")
	var env []string
	switch name {
	case "":
		bus.SetGatewayRecord("owner@example.test", "Duet")
		t.Cleanup(func() { bus.SetGatewayRecord("", "") })
		env = []string{"HOME=" + t.TempDir(), "BASHY_GATEWAY_CALLER=owner@example.test", "BASHY_GATEWAY_CLIENT=Duet", "BASHY_GATEWAY_CAP=read,write"}
		name = "manager"
	case "manager", "worker":
		if bus.CurrentGatewayRecord().Owner != "" || os.Getenv("BASHY_GATEWAY_CALLER") != "" || os.Getenv("BASHY_GATEWAY_CLIENT") != "" || os.Getenv("BASHY_GATEWAY_CAP") != "read,write" || principal.ResolveCaller().Agent != name || os.Getenv("BASHY_PRINCIPAL") != "dhnt:agent/"+name {
			t.Fatalf("incorrect launch identity for %s", name)
		}
		if name == "worker" {
			return
		}
		name = "worker"
		env = os.Environ()
	default:
		t.Fatal(name)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLaunchedAgentAndChildKeepOwnName$")
	cmd.Env = append(PrincipalEnv(env, Launch{Nick: name, Tool: "zcode", ToolName: "zcode"}), "TEST_GATEWAY_LAUNCH="+name)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", name, err, out)
	}
}
