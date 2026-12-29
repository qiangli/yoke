package git

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

func TestReinitTemplate(t *testing.T) {
	for _, source := range []string{"environment", "config", "override", "flag", "bare"} {
		t.Run(source, func(t *testing.T) {
			d := t.TempDir()
			tmp := filepath.Join(d, "template")
			admin := filepath.Join(d, "repo", ".git")
			args := []string{"init"}
			if source == "bare" {
				admin = filepath.Join(d, "repo")
				args = append(args, "--bare")
			}
			runHostApply(t, d, append(args, "--template=", "repo")...)
			lastWrite(t, admin, "hooks/pre-commit", "keep")
			if err := os.Chmod(filepath.Join(admin, "hooks/pre-commit"), 0644); err != nil {
				t.Fatal(err)
			}
			lastWrite(t, tmp, "hooks/pre-commit", "replace")
			lastWrite(t, tmp, "hooks/post-commit", "new")
			lastWrite(t, tmp, "info/nested/exclude", "ignore")
			if runtime.GOOS != "windows" {
				if err := os.Symlink("absent", filepath.Join(admin, "description")); err != nil {
					t.Fatal(err)
				}
				lastWrite(t, tmp, "description", "replace")
			}
			switch source {
			case "config", "override":
				t.Setenv("GIT_TEMPLATE_DIR", "")
				if err := os.Unsetenv("GIT_TEMPLATE_DIR"); err != nil {
					t.Fatal(err)
				}
				if source == "override" {
					args = append([]string{"-c", "init.templateDir=" + tmp}, args...)
					break
				}
				lastWrite(t, d, "global", "[init]\n templateDir = "+filepath.ToSlash(tmp)+"\n")
				t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(d, "global"))
			case "flag":
				t.Setenv("GIT_TEMPLATE_DIR", filepath.Join(d, "missing"))
				args = append(args, "--template=template")
			default:
				t.Setenv("GIT_TEMPLATE_DIR", tmp)
			}
			for range 2 {
				r, err := Exec(t.Context(), d, append(args, "repo"))
				if err != nil || r.ExitCode != 0 || !strings.HasPrefix(r.Stdout, "Reinitialized existing Git repository in ") {
					t.Fatal(r, err)
				}
			}
			for path, want := range map[string]string{"hooks/pre-commit": "keep", "hooks/post-commit": "new", "info/nested/exclude": "ignore"} {
				name := filepath.Join(admin, path)
				if got, err := os.ReadFile(name); err != nil || string(got) != want {
					t.Errorf("%s = %q, %v", path, got, err)
				}
				if runtime.GOOS != "windows" && strings.HasPrefix(path, "hooks/") {
					if fi, err := os.Stat(name); err != nil || (fi.Mode()&0111 != 0) != (want == "new") {
						t.Errorf("hook mode %s: %v %v", path, fi, err)
					}
				}
			}
			if runtime.GOOS != "windows" {
				if link, err := os.Readlink(filepath.Join(admin, "description")); err != nil || link != "absent" {
					t.Fatal(link, err)
				}
			}
		})
	}
}

func TestReinitTemplatePreflight(t *testing.T) {
	cases := []string{"blocked", "layout"}
	if runtime.GOOS != "windows" {
		cases = append(cases, "source link", "destination link")
	}
	for _, kind := range cases {
		t.Run(kind, func(t *testing.T) {
			d, tmp, outside := t.TempDir(), t.TempDir(), t.TempDir()
			runHostApply(t, d, "init", "--template=")
			admin := filepath.Join(d, ".git")
			lastWrite(t, tmp, "description", "first")
			lastWrite(t, tmp, "info/nested/exclude", "last")
			switch kind {
			case "blocked":
				lastWrite(t, admin, "info/nested", "keep")
			case "layout":
				lastWrite(t, tmp, "unexpected", "bad")
			case "source link":
				if err := os.Symlink(outside, filepath.Join(tmp, "info/link")); err != nil {
					t.Fatal(err)
				}
			case "destination link":
				if err := os.Symlink(outside, filepath.Join(admin, "info")); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GIT_TEMPLATE_DIR", tmp)
			if r, err := Exec(t.Context(), d, []string{"init"}); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
				t.Fatal(r, err)
			}
			if _, err := os.Lstat(filepath.Join(admin, "description")); !os.IsNotExist(err) {
				t.Fatal("partial template install", err)
			}
			if kind == "blocked" {
				if b, err := os.ReadFile(filepath.Join(admin, "info/nested")); err != nil || string(b) != "keep" {
					t.Fatal(string(b), err)
				}
			}
			if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
				t.Fatal(entries, err)
			}
		})
	}
}

func TestReinitTemplateGitfile(t *testing.T) {
	for _, kind := range []string{"separate", "linked"} {
		t.Run(kind, func(t *testing.T) {
			d, tmp := t.TempDir(), t.TempDir()
			repo := filepath.Join(d, "repo")
			admin := filepath.Join(d, "admin")
			if kind == "separate" {
				runHostApply(t, d, "init", "--template=", "--separate-git-dir="+admin, repo)
			} else {
				main := setupTestRepo(t)
				runHostApply(t, main, "worktree", "add", "--detach", repo)
				admin = filepath.Join(main, ".git")
			}
			lastWrite(t, tmp, "hooks/new-hook", "new")
			t.Setenv("GIT_TEMPLATE_DIR", tmp)
			if r, err := Exec(t.Context(), repo, []string{"init"}); err == nil || !strings.Contains(err.Error(), "gitfile") {
				t.Fatal(r, err)
			}
			if _, err := os.Lstat(filepath.Join(admin, "hooks/new-hook")); !os.IsNotExist(err) {
				t.Fatal("installed hook", err)
			}
		})
	}
}
