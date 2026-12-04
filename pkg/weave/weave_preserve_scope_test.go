package weave

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ClassGo sprint 743: a run exited non-zero and the "work preserved" commit
// swept an untracked manager-only notes file the brief said never to commit.
// The run-exit preservation commit records tracked edits and what the worker
// staged itself; untracked files stay untracked, on disk.
func TestWeavePreserveRunCommitKeepsUntrackedOutOfBranch(t *testing.T) {
	workspace := weaveTestRepo(t)
	weaveTestGit(t, workspace, "checkout", "-qb", "agent/weave-issue-743")
	mustWrite(t, filepath.Join(workspace, "tracked.go"), "package x\n")
	mustWrite(t, filepath.Join(workspace, "gone.go"), "package x\n")
	weaveTestGit(t, workspace, "add", ".")
	weaveTestGit(t, workspace, "commit", "-qm", "base")

	mustWrite(t, filepath.Join(workspace, "tracked.go"), "package x\n\nfunc F() {}\n")
	if err := os.Remove(filepath.Join(workspace, "gone.go")); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"pkg", "sub"} {
		if err := os.MkdirAll(filepath.Join(workspace, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(t, filepath.Join(workspace, "pkg", "staged.go"), "package pkg\n")
	weaveTestGit(t, workspace, "add", "pkg/staged.go")
	untracked := []string{"MANAGER-NOTES.txt", ".s743-gate.json", "sub/scratch.md"}
	for _, p := range untracked {
		mustWrite(t, filepath.Join(workspace, p), "keep out\n")
	}

	committed, err := weavePreserveRunCommitAs(workspace, "wip(weave #743): work preserved from a run that exited 1", "")
	if err != nil || !committed {
		t.Fatalf("preserve run commit: committed=%v err=%v", committed, err)
	}
	names := weaveTestGit(t, workspace, "show", "--name-only", "--format=", "HEAD")
	for _, want := range []string{"tracked.go", "gone.go", "pkg/staged.go"} {
		if !strings.Contains(names, want) {
			t.Fatalf("preservation commit missing in-scope %s:\n%s", want, names)
		}
	}
	status := weaveTestGit(t, workspace, "status", "--porcelain", "--untracked-files=all")
	for _, p := range untracked {
		if strings.Contains(names, p) {
			t.Fatalf("preservation commit swept untracked %s:\n%s", p, names)
		}
		if !strings.Contains(status, "?? "+p) {
			t.Fatalf("%s must remain untracked on disk; status:\n%s", p, status)
		}
	}
}

// Only untracked files: nothing in scope, so no commit and no error (the old
// path failed `git commit` on an empty index only when add -A found nothing).
func TestWeavePreserveRunCommitNoopWhenOnlyUntracked(t *testing.T) {
	workspace := weaveTestRepo(t)
	weaveTestGit(t, workspace, "checkout", "-qb", "agent/weave-issue-2")
	head := weaveTestGit(t, workspace, "rev-parse", "HEAD")
	mustWrite(t, filepath.Join(workspace, "OPERATOR_NOTES.txt"), "manager only\n")
	committed, err := weavePreserveRunCommitAs(workspace, "wip", "")
	if err != nil || committed {
		t.Fatalf("only-untracked tree: committed=%v err=%v, want no commit", committed, err)
	}
	if got := weaveTestGit(t, workspace, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved: %s -> %s", head, got)
	}
	if _, err := os.Stat(filepath.Join(workspace, "OPERATOR_NOTES.txt")); err != nil {
		t.Fatal(err)
	}
}

// Root + nested: the worker committed inside a submodule, edited the root,
// and left untracked notes at both levels. The run commit records the root
// edit and the bumped gitlink — the nested work itself lives in the
// submodule's own commit — and neither level's untracked file.
func TestWeavePreserveRunCommitRootAndNested(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	base, superOrigin, _, _ := nestedFixture(t)
	ws := cloneWorkspace(t, base, superOrigin)
	gitIdent(t, ws)
	if err := weaveHydrateSubmodules(superOrigin, ws, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	mid := filepath.Join(ws, "external", "podman", "src")
	gitIdent(t, mid)
	mustWrite(t, filepath.Join(mid, "podman.txt"), "worker edit\n")
	gitRun(t, mid, "commit", "-qam", "nested work")
	mustWrite(t, filepath.Join(mid, "NESTED-NOTES.txt"), "manager only\n")
	mustWrite(t, filepath.Join(ws, "root.txt"), "root edit\n")
	mustWrite(t, filepath.Join(ws, "ROOT-NOTES.txt"), "manager only\n")

	committed, err := weavePreserveRunCommitAs(ws, "wip(weave #9): work preserved", "")
	if err != nil || !committed {
		t.Fatalf("preserve run commit: committed=%v err=%v", committed, err)
	}
	names := trimNL(string(gitT(t, ws, "show", "--name-only", "--format=", "HEAD")))
	for _, want := range []string{"root.txt", "external/podman/src"} {
		if !strings.Contains(names, want) {
			t.Fatalf("preservation commit missing %s:\n%s", want, names)
		}
	}
	if strings.Contains(names, "NOTES") {
		t.Fatalf("preservation commit swept untracked notes:\n%s", names)
	}
	midHead := trimNL(string(gitT(t, mid, "rev-parse", "HEAD")))
	if got := trimNL(string(gitT(t, ws, "rev-parse", "HEAD:external/podman/src"))); got != midHead {
		t.Fatalf("gitlink not bumped to nested commit: %s want %s", got, midHead)
	}
	if strings.Contains(string(gitT(t, mid, "show", "--name-only", "--format=", "HEAD")), "NESTED-NOTES") {
		t.Fatal("nested commit must not hold the notes file")
	}
	for _, p := range []string{filepath.Join(ws, "ROOT-NOTES.txt"), filepath.Join(mid, "NESTED-NOTES.txt")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("untracked %s must stay on disk: %v", p, err)
		}
	}
	if st := string(gitT(t, mid, "status", "--porcelain")); !strings.Contains(st, "?? NESTED-NOTES.txt") {
		t.Fatalf("nested notes must remain untracked: %q", st)
	}
}

// Notes the run-exit commit leaves untracked — at the root AND inside a
// nested submodule — must never be lost by the cleanup that follows, and must
// never reach the delivery branch. Non-forced cleanup retains the workspace;
// `abandon --force` either retains them or salvages them privately into
// refs/salvage/* (never refs/heads), per its no-data-loss contract.
func TestWeaveExcludedNotesSurviveCleanupRootAndNested(t *testing.T) {
	root, workspace := setupAbandonNestedFixture(t)
	if err := weaveHydrateSubmodules(root, workspace, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	leaf := filepath.Join(workspace, filepath.FromSlash(nestedLeafPath))
	mustWrite(t, filepath.Join(workspace, "seed.txt"), "worker edit\n")
	mustWrite(t, filepath.Join(workspace, "ROOT-NOTES.txt"), "root manager notes\n")
	mustWrite(t, filepath.Join(leaf, "NESTED-NOTES.txt"), "nested manager notes\n")

	// Run exit (non-zero): the WIP commit on the delivery branch.
	gitT(t, workspace, "config", "user.email", "t@t")
	gitT(t, workspace, "config", "user.name", "t")
	committed, err := weavePreserveRunCommitAs(workspace, "wip(weave #1): work preserved from a run that exited 7", "")
	if err != nil || !committed {
		t.Fatalf("run-exit preserve: committed=%v err=%v", committed, err)
	}
	if tree := gitT(t, workspace, "ls-tree", "-r", "--name-only", "agent/weave-issue-1"); strings.Contains(tree, "NOTES") {
		t.Fatalf("delivery branch holds notes:\n%s", tree)
	}

	// Non-forced cleanup must retain the workspace and its untracked notes.
	if out, code := runWeave(t, "prune", "--yes", "--json"); code != 0 && !strings.Contains(out, "skipped") {
		t.Fatalf("prune: exit=%d %s", code, out)
	}
	if _, code := runWeave(t, "abandon", "1", "--yes", "--json"); code == 0 {
		t.Fatal("non-forced abandon must refuse a run holding unmerged work")
	}
	for _, p := range []string{filepath.Join(workspace, "ROOT-NOTES.txt"), filepath.Join(leaf, "NESTED-NOTES.txt")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("non-forced cleanup lost %s: %v", p, err)
		}
	}

	// Forced teardown: retained on disk, or recoverable from a private
	// salvage ref — never lost.
	if out, code := runWeave(t, "abandon", "1", "--yes", "--force", "--json"); code != 0 {
		t.Fatalf("--force abandon: exit=%d %s", code, out)
	}
	recoverable := func(onDisk, ref, path, want string) {
		t.Helper()
		if b, err := os.ReadFile(onDisk); err == nil && string(b) == want+"\n" {
			return
		}
		out, err := exec.Command("git", "-C", root, "show", ref+":"+path).Output()
		if err != nil || trimNL(string(out)) != want {
			t.Fatalf("%s lost: not on disk and not in %s (err=%v)", path, ref, err)
		}
	}
	recoverable(filepath.Join(workspace, "ROOT-NOTES.txt"), "refs/salvage/abandoned-1", "ROOT-NOTES.txt", "root manager notes")
	recoverable(filepath.Join(leaf, "NESTED-NOTES.txt"), nestedLeafRef, "NESTED-NOTES.txt", "nested manager notes")
	if heads := gitT(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/"); strings.Contains(heads, "agent/weave-issue-1") {
		if tree := gitT(t, root, "ls-tree", "-r", "--name-only", "agent/weave-issue-1"); strings.Contains(tree, "NOTES") {
			t.Fatalf("salvage leaked notes onto the delivery branch in root:\n%s", tree)
		}
	}
}
