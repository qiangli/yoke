package agentlaunch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/external/node"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
)

// ManagedACPAdapter reports whether bashy installs the tool's ACP adapter
// itself. An explicit BASHY_TOOL_BINARY_<ID> wins, as for every pinned tool.
func ManagedACPAdapter(tool fleet.Tool) bool {
	a := tool.CLI.Launch.ACPAdapter
	return a != nil && a.Managed != nil && a.Bin != tool.Binary() &&
		strings.TrimSpace(os.Getenv(fleet.ToolBinaryOverrideEnv(a.ID))) == ""
}

// EnsureACPAdapter installs the pinned adapter and the tool it drives, and
// points the launch at the adapter. The adapter gets the tool's own program
// through its declared env, never a copy it would bring along.
func EnsureACPAdapter(ctx context.Context, l Launch, tool fleet.Tool) (Launch, error) {
	a := tool.CLI.Launch.ACPAdapter
	bt, err := fleet.BinmgrTool(fleet.ACPAdapterTool(a))
	if err != nil {
		return l, err
	}
	bin, err := binmgr.Ensure(ctx, bt)
	if err != nil {
		return l, fmt.Errorf("agent launch: ACP adapter %s %s: %w (set %s to launch another one explicitly)",
			a.ID, bt.Version, err, fleet.ToolBinaryOverrideEnv(a.ID))
	}
	own, err := EnsureManaged(ctx, l)
	if err != nil {
		return l, err
	}
	env := append(append([]string{}, l.Env...), a.Managed.Env...)
	l.Env = append(env, ACPAdapterEnv(a, own, l.Model)...)
	l.Args = append([]string{}, l.Args...)
	if ext := filepath.Ext(bin); ext == ".js" || ext == ".mjs" {
		nodeBin, _, err := node.Ensure(ctx, "")
		if err != nil {
			return l, fmt.Errorf("agent launch: ACP adapter %s needs Node: %w", a.ID, err)
		}
		l.Args = append([]string{bin}, l.Args...)
		bin = nodeBin
	}
	l.Tool, l.SetupWrapped, l.ManagedTool = bin, "", nil
	return l, nil
}

// ACPAdapterEnv fills the adapter's declared env. An entry that needs a model
// is left out when none is bound.
func ACPAdapterEnv(a *fleet.ToolACPAdapter, toolPath, model string) []string {
	var out []string
	for _, kv := range a.Env {
		if model == "" && strings.Contains(kv, "{model}") {
			continue
		}
		out = append(out, strings.NewReplacer("{tool}", toolPath, "{model}", model).Replace(kv))
	}
	return out
}

// applyACPTurns puts bashy's ACP server around a tool that runs one turn per
// command (acp_turns). The tool's setup runs first, as for any other launch.
func applyACPTurns(l *Launch, tool fleet.Tool, vars fleet.LaunchVars) error {
	shell, err := SetupShell()
	if err != nil || shell == "" {
		return fmt.Errorf("agent launch: tool %q needs bashy to speak ACP for it, but bashy cannot locate itself: %v", tool.Name, err)
	}
	turns, err := json.Marshal(tool.CLI.Launch.ACPTurns)
	if err != nil {
		return err
	}
	own := l.Tool
	l.Args = append([]string{"acp", "--turns", string(turns), "--", own}, l.Args...)
	l.Tool = shell
	if err := applySetup(l, tool, vars); err != nil {
		return err
	}
	l.SetupWrapped = own
	return nil
}
