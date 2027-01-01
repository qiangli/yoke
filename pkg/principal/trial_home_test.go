package principal

import (
	"path/filepath"
	"testing"
)

func TestTrialHome(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", "")
	t.Setenv("BASHY_MB_DIR", "")
	fallback := filepath.Join(home, ".bashy", "mb")
	want := filepath.Join(root, "mb")
	if got := DefaultEnv().BoardDir; got != fallback {
		t.Fatal(got)
	}

	t.Setenv("BASHY_HOME", root)
	if got := DefaultEnv().BoardDir; got != want {
		t.Errorf("trial path %s, want %s", got, want)
	}
	override := t.TempDir()
	t.Setenv("BASHY_MB_DIR", override)
	if got := DefaultEnv().BoardDir; got != override {
		t.Fatal(got)
	}
}
