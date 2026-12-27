package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `worktree remove` deletes a linked worktree of the repository it runs in,
// and nothing else that has a .git file.
func TestWorktreeRemoveOnlyItsOwn(t *testing.T) {
	needHostGit(t)
	for _, tc := range []struct{ name, from, path, kept string }{
		{"submodule", ".", "sub", ".git/modules/sub/HEAD"},
		{"submodule by force", ".", "--force sub", ".git/modules/sub/HEAD"},
		{"worktree of the repository around it", "inner", "../../wt", "../wt/f"},
		{"worktree of another repository", ".", "../lib-wt", "../lib-wt/l"},
		{"locked", ".", "../locked", "../locked/f"},
		{"locked, by force", ".", "--force ../locked", "../locked/f"},
		{"main worktree", ".", ".", "f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top := t.TempDir()
			repo := filepath.Join(top, "r")
			for dir, file := range map[string]string{filepath.Join(top, "lib"): "l", repo: "f", filepath.Join(repo, "inner"): "i"} {
				write(t, dir, file, "one\n")
				hostGit(t, dir, "init", "-q", "-b", "main")
				hostGit(t, dir, "add", file)
				hostGit(t, dir, "commit", "-qm", "one")
			}
			hostGit(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", filepath.Join(top, "lib"), "sub")
			hostGit(t, repo, "commit", "-qm", "sub")
			hostGit(t, repo, "worktree", "add", "-q", "-b", "wt", filepath.Join(top, "wt"))
			hostGit(t, repo, "worktree", "add", "-q", "-b", "locked", filepath.Join(top, "locked"))
			hostGit(t, repo, "worktree", "lock", filepath.Join(top, "locked"))
			hostGit(t, filepath.Join(top, "lib"), "worktree", "add", "-q", "-b", "wt", filepath.Join(top, "lib-wt"))

			args := append([]string{"worktree", "remove"}, strings.Fields(tc.path)...)
			dir := filepath.Join(repo, tc.from)
			res, err := Exec(context.Background(), dir, args)
			if err == nil && res.ExitCode == 0 {
				t.Errorf("%q in %s was served", args, tc.from)
			}
			if _, err := os.Stat(filepath.Join(repo, tc.kept)); err != nil {
				t.Errorf("%s is gone", tc.kept)
			}
			if _, _, code := hostGitCode(t, dir, args...); code == 0 {
				t.Errorf("git serves %q", args)
			}
			// Its own is removed, also from a subfolder.
			hostGit(t, repo, "worktree", "unlock", filepath.Join(top, "locked"))
			write(t, repo, "d/f", "one\n")
			for from, path := range map[string]string{".": "../wt", "d": "../../locked"} {
				if _, err := RunChecked(context.Background(), filepath.Join(repo, from), []string{"worktree", "remove", path}); err != nil {
					t.Errorf("remove %s from %s: %v", path, from, err)
				}
			}
		})
	}
}

// A repository inside another one is the one a command changes.
func TestNestedRepositoryShieldsTheOuterOne(t *testing.T) {
	needHostGit(t)
	outer := t.TempDir()
	inner := filepath.Join(outer, "inner")
	for _, dir := range []string{outer, inner} {
		write(t, dir, "d/f", "one\n")
		hostGit(t, dir, "init", "-q", "-b", "main")
		hostGit(t, dir, "add", "d")
		hostGit(t, dir, "commit", "-qm", "one")
	}
	for _, args := range [][]string{{"stash"}, {"reset", "--hard"}, {"worktree", "add", "../../wt"}} {
		write(t, outer, "d/f", "outer work\n")
		write(t, inner, "d/f", "inner work\n")
		_, _ = Exec(context.Background(), filepath.Join(inner, "d"), args)
		if data, err := os.ReadFile(filepath.Join(outer, "d", "f")); err != nil || string(data) != "outer work\n" {
			t.Errorf("%q in the inner repository changed the outer one: %q, %v", args, data, err)
		}
		for _, path := range []string{"worktrees", "bashy-stash"} {
			if _, err := os.Stat(filepath.Join(outer, ".git", path)); err == nil {
				t.Errorf("%q in the inner repository wrote %s in the outer one", args, path)
			}
		}
	}
}

func TestWorktreeRemoveKeepsEmbeddedClone(t *testing.T) {
	root := initSimpleRepo(t, map[string]string{"a": "outer"})
	linked := filepath.Join(root, "linked")
	hostGit(t, root, "worktree", "add", "--detach", linked)
	hostGit(t, linked, "clone", "-q", ".", "nested")
	write(t, linked, "nested/work", "unsaved")
	res, err := Exec(t.Context(), root, []string{"worktree", "remove", "--force", linked})
	if err == nil && res.ExitCode == 0 {
		t.Fatal("removed worktree containing a clone")
	}
	if data, err := os.ReadFile(filepath.Join(linked, "nested/work")); err != nil || string(data) != "unsaved" {
		t.Fatalf("lost nested work: %q %v", data, err)
	}
}
