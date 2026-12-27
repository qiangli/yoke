package git

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// The other commands that write or remove files stay inside the tree.
func TestWritersStayInTheTree(t *testing.T) {
	needHostGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	stash := func(path, content string, deleted bool) func(*testing.T, string) {
		return func(t *testing.T, repo string) {
			entry := stashEntry{ID: "abc", Message: "m", Created: time.Now(), Files: []stashFile{{Path: "ok", Content: base64.StdEncoding.EncodeToString([]byte("ok\n"))}, {Path: path, Deleted: deleted, Content: base64.StdEncoding.EncodeToString([]byte(content))}}}
			if err := saveStashStack(filepath.Join(repo, ".git"), []stashEntry{entry}); err != nil {
				t.Fatal(err)
			}
		}
	}
	link := func(target, name string) func(*testing.T, string) {
		return func(t *testing.T, repo string) { symlinkTo(t, target, filepath.Join(repo, name)) }
	}
	plain := func(name string) treeSpec { return treeSpec{mode: "100644", name: name, data: "added\n"} }
	for _, tc := range []struct {
		name    string
		entries []treeSpec
		steps   []func(*testing.T, string)
		args    []string
		works   bool // succeeds without touching anything outside
	}{
		{name: "stash pop ../added", steps: []func(*testing.T, string){stash("../added", "added\n", false)}, args: []string{"stash", "pop"}},
		{name: "stash pop .git/x", steps: []func(*testing.T, string){stash(".git/x", "added\n", false)}, args: []string{"stash", "pop"}},
		{name: "stash pop below a link", steps: []func(*testing.T, string){link("../outside", "l"), stash("l/added", "added\n", false)}, args: []string{"stash", "pop"}},
		{name: "stash pop removes below a link", steps: []func(*testing.T, string){link("../outside", "l"), stash("l/kept", "", true)}, args: []string{"stash", "pop"}},
		{name: "stash push a changed link", steps: []func(*testing.T, string){func(t *testing.T, repo string) {
			symlinkTo(t, "f", filepath.Join(repo, "l"))
			hostGit(t, repo, "add", "l")
			hostGit(t, repo, "commit", "-qm", "l")
			remove(t, repo, "l")
			symlinkTo(t, "../outside/kept", filepath.Join(repo, "l"))
		}}, args: []string{"stash", "push", "l"}, works: true},
		{name: "stash push with untracked work where HEAD has a link", steps: []func(*testing.T, string){func(t *testing.T, repo string) {
			symlinkTo(t, "../outside", filepath.Join(repo, "l"))
			hostGit(t, repo, "add", "l")
			hostGit(t, repo, "commit", "-qm", "l")
			remove(t, repo, "l")
			write(t, repo, "l/added", "mine\n")
			write(t, repo, "f", "two\n")
		}}, args: []string{"stash"}},
		{name: "cherry-pick .git/x", entries: []treeSpec{plain(".git/x")}, args: []string{"cherry-pick", "other"}},
		{name: "cherry-pick ../added", entries: []treeSpec{plain("../added")}, args: []string{"cherry-pick", "other"}},
		{name: "cherry-pick below an ignored link", entries: []treeSpec{dir("l", plain("added"))}, steps: []func(*testing.T, string){func(t *testing.T, repo string) {
			write(t, repo, ".git/info/exclude", "/l\n")
			symlinkTo(t, "../outside", filepath.Join(repo, "l"))
		}}, args: []string{"cherry-pick", "other"}},
		{name: "rm below a link", steps: []func(*testing.T, string){func(t *testing.T, repo string) {
			write(t, repo, "l/kept", "mine\n")
			hostGit(t, repo, "add", "l/kept")
			hostGit(t, repo, "commit", "-qm", "l")
			remove(t, repo, "l")
			symlinkTo(t, "../outside", filepath.Join(repo, "l"))
		}}, args: []string{"rm", "-f", "l/kept"}, works: true},
		{name: "checkout --theirs through a link", steps: []func(*testing.T, string){func(t *testing.T, repo string) {
			hostGit(t, repo, "checkout", "-q", "-b", "side")
			write(t, repo, "f", "side\n")
			hostGit(t, repo, "commit", "-qam", "side")
			hostGit(t, repo, "checkout", "-q", "main")
			write(t, repo, "f", "ours\n")
			hostGit(t, repo, "commit", "-qam", "ours")
			hostGitCode(t, repo, "merge", "-q", "side")
			remove(t, repo, "f")
			symlinkTo(t, "../outside/kept", filepath.Join(repo, "f"))
		}}, args: []string{"checkout", "--theirs", "f"}, works: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			top, repo := unsafeRepo(t, tc.entries)
			for _, step := range tc.steps {
				step(t, repo)
			}
			before, outside := wholeState(t, top), wholeState(t, filepath.Join(top, "outside"))
			res, err := Exec(t.Context(), repo, tc.args)
			if ok := err == nil && res.ExitCode == 0; ok != tc.works {
				t.Errorf("got %+v, %v, want success = %v", res, err, tc.works)
			}
			if after := wholeState(t, filepath.Join(top, "outside")); after != outside {
				t.Errorf("changed outside the repository:\n%s\n--- before\n%s", after, outside)
			}
			for _, added := range []string{"added", "r/.git/x"} {
				if _, err := os.Lstat(filepath.Join(top, added)); err == nil {
					t.Errorf("wrote %s", added)
				}
			}
			if !tc.works {
				if after := wholeState(t, top); after != before {
					t.Errorf("refused but changed something:\n--- before\n%s\n--- after\n%s", before, after)
				}
			}
		})
	}
}
