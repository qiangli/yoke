package capability

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
)

func TestOperableLauncherBinary(t *testing.T) {
	for _, mode := range []string{"path", "configured", "provisioned", "none", "missing-configured", "nonexecutable-configured", "path-with-missing-configured"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "nonexecutable-configured" && runtime.GOOS == "windows" {
				t.Skip("Windows executable policy uses file extensions, not mode bits")
			}
			fleettest.Ring(t)
			t.Setenv("BASHY_TOOLS_PATH", "")
			t.Setenv("BASHY_BIN_CACHE", t.TempDir())
			t.Setenv(fleet.ToolBinaryOverrideEnv("opencode"), "")
			pathDir := t.TempDir()
			t.Setenv("PATH", pathDir)
			cat := fleet.New()
			old := newCatalog
			newCatalog = func() *fleet.Catalog { return cat }
			t.Cleanup(func() { newCatalog = old })
			tool, ok := cat.Tool("opencode")
			if !ok {
				t.Fatal("missing baseline tool")
			}
			configured := filepath.Join(t.TempDir(), binmgr.BinaryName("configured"))
			if strings.Contains(mode, "configured") {
				tool.CLI.Binary = configured
			}
			if err := cat.SaveTool(tool); err != nil {
				t.Fatal(err)
			}
			write := func(path string, mode os.FileMode) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("fixture"), mode); err != nil {
					t.Fatal(err)
				}
			}
			switch mode {
			case "path", "path-with-missing-configured":
				write(filepath.Join(pathDir, binmgr.BinaryName(tool.Name)), 0755)
			case "configured":
				write(configured, 0755)
			case "nonexecutable-configured":
				write(configured, 0644)
			case "provisioned":
				launch, err := agentlaunch.ResolveWithCatalog(tool.Name, agentlaunch.Options{DryRun: true, AllowUnsafe: true}, newCatalog)
				if err != nil {
					t.Fatal(err)
				}
				if launch.ManagedTool == nil {
					t.Fatal("fixture must use the launcher's provisioned binary")
				}
				write(launch.Tool, 0755)
			}
			got, note := Operable(tool.Name)
			want := mode == "path" || mode == "configured" || mode == "provisioned" || mode == "path-with-missing-configured"
			if got != want {
				t.Fatalf("Operable = %v, %q; want %v", got, note, want)
			}
			if !want {
				for _, text := range []string{"not installed", "PATH", "bashy tools set opencode --set cli.binary="} {
					if !strings.Contains(note, text) {
						t.Errorf("note %q missing %q", note, text)
					}
				}
				if strings.Contains(mode, "configured") && !strings.Contains(note, configured) {
					t.Errorf("note %q missing configured path %q", note, configured)
				}
			}
		})
	}
}
