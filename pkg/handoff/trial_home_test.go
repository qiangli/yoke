package handoff

import (
	"path/filepath"
	"testing"
)

func TestTrialHome(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", "")
	t.Setenv("BASHY_HANDOFF_DIR", "")
	fallback := filepath.Join(home, ".bashy", "handoff")
	want := filepath.Join(root, "handoff")
	if got := DefaultDir(); got != fallback {
		t.Fatal(got)
	}
	write := func(id string) {
		if _, err := Save(DefaultDir(), &Record{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	write("host")
	t.Setenv("BASHY_HOME", root)
	if rows, err := List(DefaultDir()); err != nil || len(rows) != 0 {
		t.Errorf("read host handoff: %v %v", rows, err)
	}
	write("trial")
	t.Setenv("BASHY_HOME", "")
	if rows, err := List(DefaultDir()); err != nil || len(rows) != 1 {
		t.Fatalf("changed host handoffs: %v %v", rows, err)
	}
	t.Setenv("BASHY_HOME", root)
	if got := DefaultDir(); got != want {
		t.Errorf("trial path %s, want %s", got, want)
	}
	override := t.TempDir()
	t.Setenv("BASHY_HANDOFF_DIR", override)
	if got := DefaultDir(); got != override {
		t.Fatal(got)
	}
}
