package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// remote, stash and worktree find the repository above the folder they run
// in, as git does, and take paths relative to that folder.
func TestVerbsFromASubfolder(t *testing.T) {
	needHostGit(t)
	ctx := context.Background()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hostGit(t, top, "init", "-q", "-b", "main")
	hostGit(t, top, "remote", "add", "origin", "https://example.invalid/r.git")
	write(t, top, "f", "top\n")
	write(t, top, "d/f", "one\n")
	hostGit(t, top, "add", ".")
	hostGit(t, top, "commit", "-qm", "one")
	hostGit(t, top, "branch", "side")
	sub := filepath.Join(top, "d")
	run := func(args ...string) string {
		t.Helper()
		res, err := Exec(ctx, sub, args)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%q: %+v, %v", args, res, err)
		}
		return res.Stdout
	}
	status := func() string { t.Helper(); return hostGit(t, top, "status", "--porcelain") }

	for _, args := range [][]string{{"remote"}, {"remote", "-v"}, {"worktree", "list"}} {
		if got, want := run(args...), hostGit(t, sub, args...); got != want {
			t.Errorf("%q = %q, want %q", args, got, want)
		}
	}

	write(t, top, "f", "changed\n")
	write(t, top, "d/f", "changed\n")
	write(t, top, "d/new", "untracked\n")
	run("stash", "push", "--", "f") // d/f, not f
	if got := status(); got != " M f\n?? d/new\n" {
		t.Fatalf("stash push -- f: status %q", got)
	}
	run("stash", "pop")
	run("stash")
	if got := status(); got != "?? d/new\n" {
		t.Fatalf("stash: status %q", got)
	}
	if run("stash", "list") == "" {
		t.Fatal("stash list is empty")
	}
	run("stash", "pop")
	for _, name := range []string{"f", "d/f"} {
		if data, err := os.ReadFile(filepath.Join(top, name)); err != nil || string(data) != "changed\n" {
			t.Fatalf("stash pop: %s = %q, %v", name, data, err)
		}
	}

	run("worktree", "add", "../../"+filepath.Base(top)+"-wt", "side")
	linked := top + "-wt"
	t.Cleanup(func() { os.RemoveAll(linked) })
	if got := hostGit(t, linked, "status", "--porcelain", "-b"); got != "## side\n" {
		t.Fatalf("worktree add: %q", got)
	}
	run("worktree", "remove", "../../"+filepath.Base(top)+"-wt")
	if _, err := os.Stat(linked); !os.IsNotExist(err) {
		t.Fatalf("worktree remove left the folder: %v", err)
	}

	// Outside any repository it is still a refusal.
	for _, args := range [][]string{{"remote"}, {"stash", "list"}, {"worktree", "list"}} {
		if res, err := Exec(ctx, t.TempDir(), args); err == nil && res.ExitCode == 0 {
			t.Errorf("%q outside a repository: %+v", args, res)
		}
	}
}

func TestWorktreeListAlignmentMatchesHostGit(t *testing.T) {
	needHostGit(t)
	root := eolRepo(t)
	linked := filepath.Join(t.TempDir(), "a-much-longer-worktree-name")
	hostGit(t, root, "worktree", "add", "-q", "--detach", linked)
	for _, args := range [][]string{{"worktree", "list"}, {"worktree", "list", "--porcelain"}} {
		got, err := Exec(context.Background(), root, args)
		if err != nil {
			t.Fatal(err)
		}
		if want := hostGit(t, root, args...); got.Stdout != want {
			t.Errorf("%v: got %q, want %q", args, got.Stdout, want)
		}
	}
}
