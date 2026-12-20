package agentlaunch

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

func TestManagedOpenCodeData(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(map[bool]string{false: "home", true: "xdg"}[custom], func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_DATA_HOME", "")
			src := filepath.Join(home, ".local", "share")
			if custom {
				src = filepath.Join(home, "other data")
				t.Setenv("XDG_DATA_HOME", src)
			}
			t.Setenv("BASHY_BIN_CACHE", t.TempDir())
			t.Setenv("BASHY_OFFLINE", "1")
			t.Setenv("BASHY_TOOL_BINARY_OPENCODE", "")
			cat := testCatalog(t.TempDir())
			l, err := ResolveWithCatalog("opencode", Options{DryRun: true, Steer: true, Attended: true}, cat)
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(src, "bashy-managed")
			want := "XDG_DATA_HOME=" + data
			if !slices.Contains(l.Env, want) {
				t.Fatal("managed launch shares system data")
			}
			_, env, _, err := ExecBinary("opencode", cat)
			if err != nil || !slices.Contains(env, want) {
				t.Fatal("managed exec lost data isolation")
			}
			if _, err := os.Stat(data); !os.IsNotExist(err) {
				t.Fatal("dry run wrote state")
			}
			write := func(path, body string) {
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(l.Tool, "cached fixture")
			if err := os.Chmod(l.Tool, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := EnsureManaged(context.Background(), l); err != nil {
				t.Fatal(err)
			} // signed out
			write(filepath.Join(src, "opencode", "opencode.db"), "incompatible")
			write(filepath.Join(src, "opencode", "auth.json"), "fixture")
			auth := filepath.Join(data, "opencode", "auth.json")
			for _, expected := range []string{"fixture", "managed"} {
				if _, err := EnsureManaged(context.Background(), l); err != nil {
					t.Fatal(err)
				}
				if b, err := os.ReadFile(auth); err != nil || string(b) != expected {
					t.Fatal("sign-in missing or replaced")
				}
				if st, err := os.Stat(auth); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
					t.Fatal("unsafe permissions")
				}
				if _, err := os.Stat(filepath.Join(filepath.Dir(auth), "opencode.db")); !os.IsNotExist(err) {
					t.Fatal("copied system database")
				}
				write(auth, "managed")
			}
			t.Setenv(fleet.ToolBinaryOverrideEnv("opencode"), filepath.Join(home, "custom"))
			override, err := ResolveWithCatalog("opencode", Options{DryRun: true, Steer: true, Attended: true}, cat)
			if err != nil || slices.Contains(override.Env, want) {
				t.Fatal("overrode custom binary data")
			}
		})
	}
}
