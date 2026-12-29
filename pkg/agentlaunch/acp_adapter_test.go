package agentlaunch

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
)

// bridged is a tool whose ACP adapter bashy installs; body, when not empty, is
// the adapter already in the cache.
func bridged(t *testing.T, bin, body string) fleet.Tool {
	t.Helper()
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	tool := fleet.Tool{Name: "fake", Kind: fleet.ToolKindCLI}
	tool.CLI.Binary = "fake"
	tool.CLI.Launch.ACPExec = bin + " --stdio"
	tool.CLI.Launch.ACPAdapter = &fleet.ToolACPAdapter{
		ID: "fake-acp", Bin: bin, Args: []string{"--stdio"}, Version: "1.2.3",
		Env: []string{"FAKE_PROGRAM={tool}", "FAKE_MODEL={model}"},
		Managed: &fleet.ToolManaged{
			Version: "1.2.3", License: "MIT", Env: []string{"FAKE_UPDATE=off"},
			Assets: map[string]fleet.ToolManagedAsset{
				binmgr.Platform(): {URL: "https://127.0.0.1:1/{version}/fake-acp", SHA256: strings.Repeat("0", 64)},
			},
		},
	}
	if body != "" {
		path, err := fleet.ManagedBinaryPath(fleet.ACPAdapterTool(tool.CLI.Launch.ACPAdapter))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return tool
}

func TestACPAdapterIsInstalledAndDrivesTheToolsOwnProgram(t *testing.T) {
	tool := bridged(t, "fake-acp", "the bridge")
	if !ManagedACPAdapter(tool) {
		t.Fatal("bashy does not install the adapter")
	}
	in := Launch{ToolName: "fake", Tool: "/pinned/fake", Model: "m-1", Args: []string{"--stdio"}, Env: []string{"KEEP=1"}}
	l, err := EnsureACPAdapter(context.Background(), in, tool)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(l.Tool); err != nil || string(b) != "the bridge" {
		t.Fatalf("launch runs %s: %q, %v", l.Tool, b, err)
	}
	if want := []string{"KEEP=1", "FAKE_UPDATE=off", "FAKE_PROGRAM=/pinned/fake", "FAKE_MODEL=m-1"}; !slices.Equal(l.Env, want) {
		t.Errorf("env = %v, want %v", l.Env, want)
	}
	if !slices.Equal(l.Args, []string{"--stdio"}) || l.ManagedTool != nil {
		t.Errorf("args = %v, managed = %v", l.Args, l.ManagedTool)
	}
	if len(in.Env) != 1 {
		t.Errorf("the caller's launch changed: %v", in.Env)
	}

	in.Model = ""
	if l, err = EnsureACPAdapter(context.Background(), in, tool); err != nil || slices.ContainsFunc(l.Env, func(kv string) bool { return strings.HasPrefix(kv, "FAKE_MODEL") }) {
		t.Errorf("no model bound: env = %v, %v", l.Env, err)
	}
}

func TestACPAdapterThatCannotBeInstalledNamesTheOverride(t *testing.T) {
	tool := bridged(t, "fake-acp", "")
	_, err := EnsureACPAdapter(context.Background(), Launch{ToolName: "fake", Tool: "/pinned/fake"}, tool)
	if err == nil || !strings.Contains(err.Error(), fleet.ToolBinaryOverrideEnv("fake-acp")) {
		t.Fatalf("error = %v", err)
	}
}

func TestACPAdapterOverrideWins(t *testing.T) {
	tool := bridged(t, "fake-acp", "the bridge")
	t.Setenv(fleet.ToolBinaryOverrideEnv("fake-acp"), filepath.Join(t.TempDir(), "mine"))
	if ManagedACPAdapter(tool) {
		t.Error("the operator's own adapter is ignored")
	}
}
