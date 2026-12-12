package agentlaunch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/qiangli/yoke/external/node"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

// resolveManaged points a managed tool's launch at its pinned cache path.
//
// The path is computed, not downloaded: Resolve is called from listings and
// dry runs that must not touch the network, and the consumers that actually
// spawn call EnsureManaged first. An operator override — the per-tool
// BASHY_TOOL_BINARY_<NAME> variable, or a `cli.binary:` path — wins, out loud:
// the launch then carries no ManagedTool and the override binary runs as
// given. There is no third case: a managed recipe never resolves to a bare
// PATH name.
func resolveManaged(l *Launch, tool fleet.Tool) error {
	if !tool.IsManaged() {
		return nil
	}
	if p, ok := tool.ManagedOverride(os.Getenv); ok {
		l.Tool, l.overridden = p, true
		return nil
	}
	bt, err := fleet.BinmgrTool(tool)
	if err != nil {
		return fmt.Errorf("agent launch: %w", err)
	}
	path, err := binmgr.InstallPath(bt)
	if err != nil {
		return fmt.Errorf("agent launch: tool %q managed install %s: %w (set %s to launch another binary explicitly)",
			tool.Name, bt.Version, err, fleet.ToolBinaryOverrideEnv(tool.Name))
	}
	l.Tool = path
	if tool.Name == "zcode" {
		l.Tool = zcodeBuildPath(path)
	}
	l.ManagedTool = &bt
	l.Env = append([]string(nil), tool.CLI.Managed.Env...)
	return nil
}

// EnsureManaged installs the launch's pinned tool on first use — download,
// digest-verify, cache — and returns the executable path. A cache hit costs
// no network. A launch without a managed install returns Tool unchanged.
//
// Failure is the launch's failure: there is deliberately no fallback to a
// PATH or Homebrew copy of the tool, because an unpinned binary is exactly
// what the pin exists to keep out of a measured run. The error names the
// override that lets an operator choose one explicitly.
func EnsureManaged(ctx context.Context, l Launch) (string, error) {
	if l.ManagedTool == nil {
		return l.Tool, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var path string
	var err error
	if l.ToolName == "zcode" {
		path, err = ensureZcodeSource(ctx, *l.ManagedTool)
	} else {
		path, err = binmgr.Ensure(ctx, *l.ManagedTool)
	}
	if err != nil {
		return "", fmt.Errorf("agent launch: tool %q managed install %s: %w (no PATH fallback; set %s to launch another binary explicitly)",
			l.ToolName, l.ManagedTool.Version, err, fleet.ToolBinaryOverrideEnv(l.ToolName))
	}
	return path, nil
}

const zcodeNodeVersion = "24.14.0" // upstream mise.toml at the pinned source commit

var zcodeBuildMu sync.Mutex

func zcodeBuildPath(sourceEntry string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(sourceEntry))), "zcode")
}

// ensureZcodeSource uses binmgr for the verified source tree and bashy's Node
// provisioner for the build runtime. The published release has no CLI asset.
func ensureZcodeSource(ctx context.Context, pin binmgr.Tool) (string, error) {
	entry, err := binmgr.Ensure(ctx, pin)
	if err != nil {
		return "", err
	}
	dest := zcodeBuildPath(entry)
	zcodeBuildMu.Lock()
	defer zcodeBuildMu.Unlock()
	if fi, err := os.Stat(dest); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
		return dest, nil
	}
	root := filepath.Dir(filepath.Dir(entry))
	nodeBin, binDir, err := node.Ensure(ctx, zcodeNodeVersion)
	if err != nil {
		return "", fmt.Errorf("provision Node.js %s: %w", zcodeNodeVersion, err)
	}
	corepack := filepath.Join(binDir, "corepack")
	for _, args := range [][]string{{"pnpm", "install", "--frozen-lockfile"}, {"pnpm", "--filter", "@zcode/cli...", "build"}} {
		cmd := exec.CommandContext(ctx, corepack, args...)
		cmd.Dir = root
		cmd.Env = append(secrets.ScrubAgentEnv(os.Environ()), "PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"), "COREPACK_ENABLE_PROJECT_SPEC=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("zcode source build (%s): %w: %s", strings.Join(args, " "), err, out)
		}
	}
	js := filepath.Join(root, "apps", "zcode-cli", "packages", "cli", "dist", "zcode.cjs")
	if _, err := os.Stat(js); err != nil {
		return "", fmt.Errorf("zcode build did not produce %s: %w", js, err)
	}
	// Pin the runtime too: the wrapper invokes the provisioned Node path, not
	// whichever node happens to be on PATH when a later worker launches.
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
	content := "#!/bin/sh\nexec " + quote(nodeBin) + " " + quote(js) + " \"$@\"\n"
	tmp := dest + ".partial"
	if err := os.WriteFile(tmp, []byte(content), 0o755); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return dest, nil
}

// ApplyLaunchEnv sets the launch's registry-declared KEY=VALUE pairs on a
// child environment, replacing any inherited value of the same name: the
// recipe's self-update switch must hold even when the operator's shell says
// otherwise, or the pin is not a pin.
func ApplyLaunchEnv(env []string, l Launch) []string {
	if len(l.Env) == 0 {
		return env
	}
	out := append([]string(nil), env...)
	for _, kv := range l.Env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			continue
		}
		kept := out[:0]
		for _, e := range out {
			if !strings.HasPrefix(e, key+"=") {
				kept = append(kept, e)
			}
		}
		out = append(kept, kv)
	}
	return out
}

// GenieEffortEnv is the environment variable bashy genie (the ycode tool) reads
// its reasoning effort from; genie has no effort flag.
const GenieEffortEnv = "GENIE_EFFORT"

// EffortEnv is the launch env that tells tool to run at effort: GENIE_EFFORT
// for genie (ycode), nil for every other tool (claude and codex take argv
// flags, applied by the consumer) and for an undeclared effort.
func EffortEnv(tool, effort string) []string {
	if effort == "" || (tool != YcodeToolName && tool != "genie") {
		return nil
	}
	return []string{GenieEffortEnv + "=" + effort}
}

// ToolFailure reports the first stdout line the launch's recipe declares as a
// failure event, for a consumer that captured a clean exit and must decide
// whether to believe it.
func ToolFailure(l Launch, stdout []byte) (string, bool) {
	return l.FailEvents.FirstMatch(stdout)
}
