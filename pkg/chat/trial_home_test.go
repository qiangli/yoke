package chat

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestTrialHome(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", "")
	t.Setenv("BASHY_SHIM_DIR", "")
	fallback := filepath.Join(home, ".bashy", "shims")
	want := filepath.Join(root, "shims")
	if got := shimDir(); got != fallback {
		t.Fatal(got)
	}
	if runtime.GOOS != "windows" {
		if ensureShims("/host/bashy") == "" {
			t.Fatal("seed")
		}
		t.Setenv("BASHY_HOME", root)
		if ensureShims("/trial/bashy") == "" {
			t.Fatal("trial")
		}
		for _, name := range []string{"sh", "bash", "zsh"} {
			for path, binary := range map[string]string{fallback: "/host/bashy", want: "/trial/bashy"} {
				data, err := os.ReadFile(filepath.Join(path, name))
				if err != nil || !strings.Contains(string(data), binary) {
					t.Errorf("%s %s: %s %v", path, name, data, err)
				}
			}
		}
	}
	t.Setenv("BASHY_HOME", root)
	if got := shimDir(); got != want {
		t.Errorf("trial path %s, want %s", got, want)
	}
	override := t.TempDir()
	t.Setenv("BASHY_SHIM_DIR", override)
	if got := shimDir(); got != override {
		t.Fatal(got)
	}
}
