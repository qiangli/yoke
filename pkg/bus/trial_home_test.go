package bus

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
	if got := BoardDir(); got != fallback {
		t.Fatal(got)
	}
	write := func() {
		if err := PostMessage(Post{From: "alice", Body: "trial"}); err != nil {
			t.Fatal(err)
		}
	}
	write()
	t.Setenv("BASHY_HOME", root)
	if rows, err := Posts(); err != nil || len(rows) != 0 {
		t.Errorf("read host board: %v %v", rows, err)
	}
	write()
	t.Setenv("BASHY_HOME", "")
	if rows, err := Posts(); err != nil || len(rows) != 1 {
		t.Fatalf("changed host board: %v %v", rows, err)
	}
	t.Setenv("BASHY_HOME", root)
	if got := BoardDir(); got != want {
		t.Errorf("trial path %s, want %s", got, want)
	}
	override := t.TempDir()
	t.Setenv("BASHY_MB_DIR", override)
	if got := BoardDir(); got != override {
		t.Fatal(got)
	}
}
