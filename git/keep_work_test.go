package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Verbs that write into the working tree meet changed, staged, untracked and
// ignored files in their way. They leave the files that real git leaves; where
// both refuse, nothing has changed.
func TestVerbsKeepLocalWork(t *testing.T) {
	needHostGit(t)
	patchOf := func(t *testing.T, dir string) {
		if err := os.WriteFile(filepath.Join(dir, ".git", "p"), []byte(hostGit(t, dir, "diff", "side", "main")), 0o644); err != nil {
			t.Fatal(err)
		}
		hostGit(t, dir, "checkout", "-q", "side")
	}
	sub := func(t *testing.T, dir string) string {
		lib := filepath.Join(dir, ".git", "lib")
		write(t, lib, ".gitignore", ".env\n")
		write(t, lib, "l", "one\n")
		hostGit(t, lib, "init", "-q", "-b", "main")
		hostGit(t, lib, "add", ".")
		hostGit(t, lib, "commit", "-qm", "one")
		hostGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", lib, "sub")
		hostGit(t, dir, "commit", "-qm", "sub")
		s := filepath.Join(dir, "sub")
		write(t, s, "l", "two\n")
		write(t, s, "later", "two\n")
		hostGit(t, s, "add", ".")
		hostGit(t, s, "commit", "-qm", "two") // moved ahead of the pin
		write(t, s, "new", "work\n")
		write(t, s, ".env", "work\n")
		return s
	}
	for _, tc := range []struct {
		name  string
		args  string
		setup func(*testing.T, string)
	}{
		{"rm beside untracked", "rm -r d", func(t *testing.T, dir string) { write(t, dir, "d/.env", "work\n") }},
		{"rm changed", "rm f", func(t *testing.T, dir string) { write(t, dir, "f", "work\n") }},
		{"rm staged", "rm f", func(t *testing.T, dir string) { write(t, dir, "f", "work\n"); hostGit(t, dir, "add", "f") }},
		{"rm untracked", "rm new", func(*testing.T, string) {}},
		{"rm ignored", "rm .env", func(*testing.T, string) {}},
		{"rm a submodule with work", "rm sub", func(t *testing.T, dir string) { sub(t, dir) }},
		{"rm a submodule with untracked work", "rm sub", func(t *testing.T, dir string) {
			s := sub(t, dir)
			hostGit(t, s, "reset", "-q", "--hard", "HEAD~1")
		}},
		{"checkout a file", "checkout -- f", func(t *testing.T, dir string) { write(t, dir, "f", "work\n") }},
		{"checkout an untracked file", "checkout -- new", func(*testing.T, string) {}},
		{"apply", "apply .git/p", patchOf},
		{"apply over changed", "apply .git/p", func(t *testing.T, dir string) { patchOf(t, dir); write(t, dir, "f", "work\n") }},
		{"apply over untracked", "apply .git/p", func(t *testing.T, dir string) { patchOf(t, dir); write(t, dir, "later", "work\n") }},
		{"apply over ignored", "apply .git/p", func(t *testing.T, dir string) {
			patchOf(t, dir)
			write(t, dir, ".git/info/exclude", "later\n")
			write(t, dir, "later", "work\n")
		}},
		{"apply removes changed", "apply .git/p", func(t *testing.T, dir string) { patchOf(t, dir); write(t, dir, "gone/f", "work\n") }},
		{"apply removes beside untracked", "apply .git/p", func(t *testing.T, dir string) { patchOf(t, dir); write(t, dir, "gone/new", "work\n") }},
		{"merge over untracked", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "later", "work\n")
		}},
		{"merge over changed", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "f", "work\n")
		}},
		{"merge over staged", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "f", "work\n")
			hostGit(t, dir, "add", "f")
		}},
		{"merge removes changed", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "gone/f", "work\n")
		}},
		{"merge over a folder", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "later/new", "work\n")
		}},
		{"merge over an ignored folder", "merge main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "later/.env", "work\n")
		}},
		{"checkout over a folder", "checkout main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "later/new", "work\n")
		}},
		{"cherry-pick over untracked", "cherry-pick main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "later", "work\n")
		}},
		{"cherry-pick over changed", "cherry-pick main", func(t *testing.T, dir string) {
			hostGit(t, dir, "checkout", "-q", "side")
			write(t, dir, "f", "work\n")
		}},
		{"revert over untracked", "revert --no-edit HEAD", func(t *testing.T, dir string) { write(t, dir, "gone/f", "work\n") }},
		{"revert over changed", "revert --no-edit HEAD", func(t *testing.T, dir string) { write(t, dir, "later", "work\n") }},
		{"submodule update", "submodule update", func(t *testing.T, dir string) { sub(t, dir) }},
		{"submodule update over changed", "submodule update", func(t *testing.T, dir string) { write(t, sub(t, dir), "l", "work\n") }},
		{"submodule update over staged", "submodule update", func(t *testing.T, dir string) {
			s := sub(t, dir)
			write(t, s, "l", "work\n")
			hostGit(t, s, "add", "l")
		}},
		{"submodule update removes changed", "submodule update", func(t *testing.T, dir string) { write(t, sub(t, dir), "later", "work\n") }},
		{"submodule update at the pin", "submodule update", func(t *testing.T, dir string) {
			s := sub(t, dir)
			hostGit(t, dir, "add", "sub")
			write(t, s, "l", "work\n")
		}},
		{"submodule update over untracked", "submodule update", func(t *testing.T, dir string) {
			s := sub(t, dir)
			hostGit(t, dir, "add", "sub")
			hostGit(t, s, "checkout", "-q", "HEAD~1")
			write(t, s, "later", "work\n")
		}},
		{"submodule update init over a folder with files", "submodule update --init", func(t *testing.T, dir string) {
			sub(t, dir)
			hostGit(t, dir, "submodule", "--quiet", "deinit", "-f", "sub")
			write(t, dir, "sub/new", "work\n")
		}},
		{"submodule update puts missing files back after deinit", "submodule update --init", func(t *testing.T, dir string) {
			s := sub(t, dir)
			hostGit(t, s, "reset", "-q", "--hard", "HEAD~1")
			hostGit(t, dir, "submodule", "--quiet", "deinit", "-f", "sub")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ours, theirs := keepRepo(t), keepRepo(t)
			tc.setup(t, ours)
			tc.setup(t, theirs)
			files := func(dir string) string {
				tree := strings.ReplaceAll(treeOf(t, dir), strings.ReplaceAll(dir, `\`, `\\`), "<top>")
				return strings.ReplaceAll(tree, dir, "<top>")
			}
			before := files(ours)
			res, err := Exec(context.Background(), ours, strings.Fields(tc.args))
			got := files(ours)
			if err != nil {
				if got != before {
					t.Fatalf("not served, but files changed from:\n%s\nto:\n%s", before, got)
				}
				t.Logf("not served: %v", err)
				return
			}
			_, _, code := hostGitCode(t, theirs, append([]string{"-c", "protocol.file.allow=always"}, strings.Fields(tc.args)...)...)
			if (res.ExitCode == 0) != (code == 0) {
				t.Errorf("exit %d (%s), git %d", res.ExitCode, res.Stderr, code)
			}
			if want := files(theirs); got != want {
				t.Errorf("files are:\n%s\ngit leaves:\n%s", got, want)
			}
			if got, want := hostGit(t, ours, "status", "--porcelain"), hostGit(t, theirs, "status", "--porcelain"); got != want {
				t.Errorf("status is:\n%s\ngit has:\n%s", got, want)
			}
		})
	}
}

// stash pop never writes over work done after the stash; the entry stays.
func TestStashPopKeepsLaterWork(t *testing.T) {
	needHostGit(t)
	for name, later := range map[string]func(t *testing.T, dir string){
		"nothing":          func(*testing.T, string) {},
		"same file":        func(t *testing.T, dir string) { write(t, dir, "f", "later\n") },
		"same file staged": func(t *testing.T, dir string) { write(t, dir, "f", "later\n"); hostGit(t, dir, "add", "f") },
		"removed file":     func(t *testing.T, dir string) { write(t, dir, "later", "later\n") },
		"untracked where a stashed new file goes": func(t *testing.T, dir string) { write(t, dir, "added", "later\n") },
		"ignored where a stashed new file goes": func(t *testing.T, dir string) {
			write(t, dir, ".git/info/exclude", "added\n")
			write(t, dir, "added", "later\n")
		},
		"folder where a stashed new file goes": func(t *testing.T, dir string) { write(t, dir, "added/new", "later\n") },
		"other file":                           func(t *testing.T, dir string) { write(t, dir, "d/f", "later\n") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ours, theirs := keepRepo(t), keepRepo(t)
			for _, dir := range []string{ours, theirs} {
				write(t, dir, "f", "stashed\n")
				write(t, dir, "added", "stashed\n")
				hostGit(t, dir, "add", "added")
				if err := os.Remove(filepath.Join(dir, "later")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := RunChecked(context.Background(), ours, []string{"stash"}); err != nil {
				t.Fatal(err)
			}
			hostGit(t, theirs, "stash", "-q")
			later(t, ours)
			later(t, theirs)
			before := treeOf(t, ours)
			res, err := Exec(context.Background(), ours, []string{"stash", "pop"})
			_, _, code := hostGitCode(t, theirs, "stash", "pop")
			got, want := treeOf(t, ours), treeOf(t, theirs)
			if err != nil || res.ExitCode != 0 {
				// A refusal is right only with nothing changed and the entry kept.
				if got != before {
					t.Errorf("refused (%+v, %v), but files changed from:\n%s\nto:\n%s", res, err, before, got)
				}
				list, err := RunChecked(context.Background(), ours, []string{"stash", "list"})
				if err != nil || list == "" {
					t.Errorf("the entry is gone: %v", err)
				}
				if code == 0 {
					t.Logf("git serves this one")
				}
				return
			}
			if code != 0 || got != want {
				t.Errorf("served; git exits %d. files are:\n%s\ngit leaves:\n%s", code, got, want)
			}
		})
	}
}
