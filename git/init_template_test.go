package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLastInitTemplate(t *testing.T) {
	d, tmp := t.TempDir(), t.TempDir()
	t.Setenv("GIT_TEMPLATE_DIR", tmp)
	lastWrite(t, tmp, "description", "example\n")
	lastWrite(t, tmp, "hooks/pre-commit", "#!/bin/sh\nexit 0\n")
	lastWrite(t, tmp, "info/exclude", "ignored\n")
	for _, args := range [][]string{{"init", "project"}, {"init", "--bare", "store"}} {
		r, e := Exec(t.Context(), d, args)
		if e != nil || r.ExitCode != 0 {
			t.Errorf("%v %v", r, e)
			continue
		}
		admin := filepath.Join(d, args[len(args)-1])
		if len(args) == 2 {
			admin = filepath.Join(admin, ".git")
		}
		for _, name := range []string{"description", "info/exclude", "hooks/pre-commit"} {
			want, _ := os.ReadFile(filepath.Join(tmp, name))
			if b, e := os.ReadFile(filepath.Join(admin, name)); e != nil || string(b) != string(want) {
				t.Errorf("%s %q %v", name, b, e)
			}
		}
	}
}
func TestLastExcludeTemplate(t *testing.T) {
	d, tmp := setupTestRepo(t), t.TempDir()
	lastWrite(t, tmp, "info/exclude", "cache\n")
	t.Setenv("GIT_TEMPLATE_DIR", tmp)
	r, e := Exec(t.Context(), d, []string{"init", "target"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if b, e := os.ReadFile(filepath.Join(d, "target/.git/info/exclude")); e != nil || string(b) != "cache\n" {
		t.Fatal(string(b), e)
	}
}

func TestLastEmptyTemplate(t *testing.T) {
	d := t.TempDir()
	t.Setenv("GIT_TEMPLATE_DIR", "")
	r, e := Exec(t.Context(), d, []string{"init", "project"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if _, e := os.Stat(filepath.Join(d, "project/.git/info")); !os.IsNotExist(e) {
		t.Error("unexpected info directory")
	}
}

func TestLastDisableTemplate(t *testing.T) {
	d := t.TempDir()
	t.Setenv("GIT_TEMPLATE_DIR", t.TempDir())
	r, e := Exec(t.Context(), d, []string{"init", "--template=", "repo"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if _, e := os.Stat(filepath.Join(d, "repo/.git/info")); !os.IsNotExist(e) {
		t.Fatal("unexpected info directory")
	}
}
