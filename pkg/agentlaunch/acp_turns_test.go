package agentlaunch

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// A tool with acp_turns runs behind bashy's ACP server, after its own setup.
func TestACPTurnsLaunch(t *testing.T) {
	prev := SetupShell
	SetupShell = func() (string, error) { return "/opt/bashy", nil }
	t.Cleanup(func() { SetupShell = prev })
	for _, setup := range []string{"", "echo ready"} {
		tool := fleet.Tool{Name: "turner"}
		tool.CLI.Launch.Setup = setup
		tool.CLI.Launch.ACPTurns = &fleet.ToolACPTurns{Prompt: "--prompt", Resume: "--resume", Session: "id", Text: "answer"}
		l := Launch{Tool: "/opt/turner", Args: []string{"--json"}}
		if err := applyACPTurns(&l, tool, fleet.LaunchVars{}); err != nil {
			t.Fatal(err)
		}
		want := `acp --turns {"prompt":"--prompt","resume":"--resume","session":"id","text":"answer"} -- /opt/turner --json`
		if got := strings.Join(l.Args, " "); l.Tool != "/opt/bashy" || !strings.HasSuffix(got, want) || setup == "" && got != want {
			t.Errorf("setup %q: %s %s", setup, l.Tool, got)
		}
		if l.SetupWrapped != "/opt/turner" {
			t.Errorf("setup %q: SetupWrapped = %q, want the tool", setup, l.SetupWrapped)
		}
	}
}
