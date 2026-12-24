package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// worktree add refuses a commit that must not be written, with an error, and
// leaves nothing behind.
func TestWorktreeAddRefusesUnsafePaths(t *testing.T) {
	needHostGit(t)
	for name, entries := range map[string][]treeSpec{
		"file .git/x":        {file(".git/x")},
		"file ../added":      {file("../added")},
		"dir .git":           {dir(".git", file("added"))},
		"link and directory": {{mode: "120000", name: "both", data: "../outside"}, dir("both", file("added"))},
		"link and slash":     {{mode: "120000", name: "both", data: "../outside"}, file("both/added")},
	} {
		for _, args := range [][]string{
			{"worktree", "add", "../wt", "other"},
			{"worktree", "add", "--detach", "../wt", "other"},
			{"worktree", "add", "-b", "x", "../wt", "other"},
		} {
			t.Run(name+"/"+strings.Join(args[2:], " "), func(t *testing.T) {
				top, repo := unsafeRepo(t, entries)
				before := wholeState(t, top)
				res, err := Exec(t.Context(), repo, args)
				if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "invalid path") {
					t.Errorf("got %+v, %v, want exit 128 naming the path", res, err)
				}
				if after := wholeState(t, top); after != before {
					t.Errorf("left something behind:\n--- before\n%s\n--- after\n%s", before, after)
				}
			})
		}
	}
}

// unsafeRepo makes top/r with a branch other that holds entries, and
// top/outside with a file that must not change.
func unsafeRepo(t *testing.T, entries []treeSpec) (top, repo string) {
	t.Helper()
	top = t.TempDir()
	repo = filepath.Join(top, "r")
	write(t, top, "outside/kept", "mine\n")
	hostGit(t, top, "init", "-q", "-b", "main", "r")
	hostGit(t, repo, "config", "user.email", "t@example.com")
	hostGit(t, repo, "config", "user.name", "T")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGit(t, repo, "add", "f")
	hostGit(t, repo, "commit", "-qm", "c1")
	tree := writeRawTree(t, repo, append(append([]treeSpec(nil), entries...), treeSpec{mode: "100644", name: "f", data: "one\n"}))
	hostGit(t, repo, "update-ref", "refs/heads/other", hostGitInput(t, repo, "other", "commit-tree", tree, "-p", "main"))
	return top, repo
}
