package git

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestWorktreeAddKeepsSubmodules: the new worktree is clean and the next
// commit there keeps the submodule.
func TestWorktreeAddKeepsSubmodules(t *testing.T) {
	needHostGit(t)
	dir := keepRepo(t)
	pin := strings.TrimSpace(hostGit(t, dir, "rev-parse", "HEAD"))
	write(t, dir, ".gitmodules", "[submodule \"sub\"]\n\tpath = deep/sub\n\turl = ../sub\n")
	hostGit(t, dir, "add", ".gitmodules")
	hostGit(t, dir, "update-index", "--add", "--cacheinfo", "160000,"+pin+",deep/sub")
	hostGit(t, dir, "commit", "-qm", "sub")
	linked := filepath.Join(t.TempDir(), "wt")
	engine(t, dir, "worktree", "add", linked)
	if st := hostGit(t, linked, "status", "--porcelain"); st != "" {
		t.Errorf("host git status in the new worktree:\n%s", st)
	}
	write(t, linked, "new", "1\n")
	engine(t, linked, "add", "new")
	engine(t, linked, "commit", "-m", "new")
	if tree := hostGit(t, linked, "ls-tree", "HEAD", "deep/sub"); !strings.Contains(tree, pin) {
		t.Errorf("the commit has %q for the submodule", tree)
	}
}

// TestTypedCallsInHostWorktree: what the typed calls write in a worktree made
// by host git is where host git looks for it.
func TestTypedCallsInHostWorktree(t *testing.T) {
	needHostGit(t)
	dir := keepRepo(t)
	linked := filepath.Join(t.TempDir(), "wt")
	hostGit(t, dir, "worktree", "add", "-q", "-b", "linked", linked)
	write(t, linked, "n", "one\n")
	if _, err := Add(AddOptions{RepoPath: linked, Path: "n"}); err != nil {
		t.Fatal(err)
	}
	hostGit(t, linked, "commit", "-qm", "by host git")
	write(t, linked, "n", "two\n")
	if _, err := Add(AddOptions{RepoPath: linked, All: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(CommitOptions{RepoPath: linked, Message: "typed", AuthorName: "t", AuthorEmail: "t@t"}); err != nil {
		t.Fatal(err)
	}
	if _, err := TagCreate(TagOptions{RepoPath: linked, Name: "v1"}); err != nil {
		t.Fatal(err)
	}
	if got := hostGit(t, dir, "log", "-2", "--format=%s", "linked"); got != "typed\nby host git\n" {
		t.Errorf("branch linked has %q", got)
	}
	if got := hostGit(t, dir, "show", "v1:n"); got != "two\n" {
		t.Errorf("v1:n is %q", got)
	}
	if out := hostGit(t, dir, "fsck", "--connectivity-only"); strings.Contains(out, "missing") {
		t.Error(out)
	}
	if stray, _ := filepath.Glob(filepath.Join(dir, ".git", "worktrees", "wt", "objects", "??")); len(stray) > 0 {
		t.Errorf("objects outside the object store: %v", stray)
	}
	if _, err := Reset(ResetOpts{RepoPath: linked, Mode: ResetHard, Commit: "HEAD~1"}); err != nil {
		t.Fatal(err)
	}
	if st := hostGit(t, linked, "status", "--porcelain"); st != "" {
		t.Error(st)
	}
}

// TestCloneDetachedHEAD clones a source whose HEAD no branch leads to.
func TestCloneDetachedHEAD(t *testing.T) {
	needHostGit(t)
	src := t.TempDir()
	hostGit(t, src, "init", "-q", "-b", "main")
	write(t, src, "f", "one\n")
	hostGit(t, src, "add", ".")
	hostGit(t, src, "commit", "-qm", "one")
	hostGit(t, src, "checkout", "-q", "--detach")
	write(t, src, "f", "detached\n")
	hostGit(t, src, "commit", "-qam", "detached")
	want := hostGit(t, src, "rev-parse", "HEAD")
	for _, shared := range []bool{false, true} {
		dst := filepath.Join(t.TempDir(), "c")
		if _, err := Clone(CloneOptions{URL: src, Path: dst, Shared: shared}); err != nil {
			t.Fatalf("shared=%v: %v", shared, err)
		}
		if got := hostGit(t, dst, "rev-parse", "HEAD"); got != want {
			t.Errorf("HEAD %s want %s", got, want)
		}
		if ref := strings.TrimSpace(hostGit(t, dst, "rev-parse", "--abbrev-ref", "HEAD")); ref != "HEAD" {
			t.Errorf("HEAD is on %s", ref)
		}
		if st := hostGit(t, dst, "status", "--porcelain"); st != "" {
			t.Error(st)
		}
		host := filepath.Join(t.TempDir(), "h")
		hostGit(t, src, "clone", "-q", src, host)
		if got, want := hostGit(t, dst, "for-each-ref"), hostGit(t, host, "for-each-ref"); got != want {
			t.Errorf("refs\n%swant\n%s", got, want)
		}
	}
}
