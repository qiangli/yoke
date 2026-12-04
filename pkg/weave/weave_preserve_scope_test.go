package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFileT(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// ClassGo sprint 743: a run exited non-zero and the "work preserved" commit
// swept an untracked manager-only notes file the brief said never to commit.
// The preservation commit must keep tracked edits and genuine new worker
// files, and leave notes, untracked gate evidence and .weaveignore matches
// untracked and on disk.
func TestMaybeAutoCommitSkipsUntrackedOutsideStoryScope(t *testing.T) {
	workspace := weaveTestRepo(t)
	weaveTestGit(t, workspace, "checkout", "-qb", "agent/weave-issue-743")
	writeFileT(t, filepath.Join(workspace, "tracked.go"), "package x\n")
	writeFileT(t, filepath.Join(workspace, "docs", "MY-NOTES.md"), "tracked notes are repo-owned\n")
	weaveTestGit(t, workspace, "add", ".")
	weaveTestGit(t, workspace, "commit", "-qm", "base")

	// Operator exclude list, untracked (a manager drops it in the workspace).
	writeFileT(t, filepath.Join(workspace, ".weaveignore"), "# manager scratch\nscratch/\n*.local.log\n")

	// Worker output: an edit to a tracked file, a new source file, an edit to
	// a tracked file whose name matches a default exclude.
	writeFileT(t, filepath.Join(workspace, "tracked.go"), "package x\n\nfunc F() {}\n")
	writeFileT(t, filepath.Join(workspace, "pkg", "new.go"), "package pkg\n")
	writeFileT(t, filepath.Join(workspace, "docs", "MY-NOTES.md"), "edited\n")

	// Outside the story scope: must never be auto-committed.
	outside := []string{
		"MANAGER-NOTES.txt",
		"sub/S743_NOTES.txt",
		".s757-gate.json",
		"scratch/plan.md",
		"run.local.log",
		".weaveignore",
	}
	for _, p := range outside {
		writeFileT(t, filepath.Join(workspace, p), "keep out\n")
	}
	// A stray `git add` of a notes file must not ride the wrapper's commit.
	weaveTestGit(t, workspace, "add", "MANAGER-NOTES.txt")

	committed, err := maybeAutoCommit(workspace, "wip(weave #743): work preserved from a run that exited 1")
	if err != nil {
		t.Fatal(err)
	}
	if !committed {
		t.Fatal("expected a preservation commit")
	}
	names := weaveTestGit(t, workspace, "show", "--name-only", "--format=", "HEAD")
	for _, want := range []string{"tracked.go", "pkg/new.go", "docs/MY-NOTES.md"} {
		if !strings.Contains(names, want) {
			t.Fatalf("preservation commit missing %s:\n%s", want, names)
		}
	}
	for _, bad := range outside {
		if strings.Contains(names, bad) {
			t.Fatalf("preservation commit swept out-of-scope %s:\n%s", bad, names)
		}
		if _, err := os.Stat(filepath.Join(workspace, bad)); err != nil {
			t.Fatalf("out-of-scope %s must stay on disk: %v", bad, err)
		}
	}
	status := weaveTestGit(t, workspace, "status", "--porcelain", "--untracked-files=all")
	for _, p := range outside {
		if !strings.Contains(status, "?? "+p) {
			t.Fatalf("%s should remain untracked; status:\n%s", p, status)
		}
	}
}

// Only excluded untracked files: nothing in scope, so no commit (and no
// error from committing an empty index).
func TestMaybeAutoCommitNoCommitWhenOnlyExcludedFiles(t *testing.T) {
	workspace := weaveTestRepo(t)
	weaveTestGit(t, workspace, "checkout", "-qb", "agent/weave-issue-2")
	head := weaveTestGit(t, workspace, "rev-parse", "HEAD")
	writeFileT(t, filepath.Join(workspace, "OPERATOR_NOTES.txt"), "manager only\n")
	committed, err := maybeAutoCommit(workspace, "wip")
	if err != nil {
		t.Fatal(err)
	}
	if committed {
		t.Fatal("must not commit when only out-of-scope files are present")
	}
	if got := weaveTestGit(t, workspace, "rev-parse", "HEAD"); got != head {
		t.Fatalf("HEAD moved: %s -> %s", head, got)
	}
}

func TestWeavePreserveExcluded(t *testing.T) {
	pats := append(append([]string(nil), weaveDefaultPreserveExcludes...), "scratch/", "a/b/*.tmp", "build")
	cases := map[string]bool{
		"NOTES.txt":           true,
		"x/MANAGER-NOTES.txt": true,
		".s757-gate.json":     true,
		"x/.s12-gate.json":    true,
		".weaveignore":        true,
		"scratch/x/y.md":      true,
		"deep/scratch/z":      true,
		"a/b/c.tmp":           true,
		"build":               true,
		"main.go":             false,
		"notes.go":            false,
		"a/c.tmp":             false,
		"gate.json":           false,
	}
	for p, want := range cases {
		if got := weavePreserveExcluded(p, pats); got != want {
			t.Errorf("weavePreserveExcluded(%q) = %v, want %v", p, got, want)
		}
	}
}
