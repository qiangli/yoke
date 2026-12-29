package git

import (
	"context"
	"path/filepath"
	"testing"
)

func TestPackedRefsDeletePreservesOthers(t *testing.T) {
	needHostGitBinary(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	commitFiles(t, dir, map[string]string{"file": "content\n"}, "first")
	hostGit(t, dir, "branch", "delete-me")
	hostGit(t, dir, "branch", "keep")
	hostGit(t, dir, "tag", "keep-tag")
	want := hostGit(t, dir, "rev-parse", "keep")
	bare := filepath.Join(t.TempDir(), "remote.git")
	hostGit(t, dir, "init", "-q", "--bare", bare)
	hostGit(t, dir, "remote", "add", "origin", bare)
	hostGit(t, dir, "push", "-q", "origin", "main", "keep", "delete-me")
	hostGit(t, dir, "pack-refs", "--all", "--prune")
	hostGit(t, bare, "pack-refs", "--all", "--prune")
	run := func(args ...string) {
		t.Helper()
		res, err := Exec(context.Background(), dir, args)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%v: result=%+v error=%v", args, res, err)
		}
	}
	run("branch", "-d", "delete-me")
	if _, _, code := hostGitCode(t, dir, "show-ref", "--verify", "refs/heads/delete-me"); code == 0 {
		t.Fatal("deleted branch remains")
	}
	run("push", "origin", "--delete", "delete-me")
	if _, _, code := hostGitCode(t, bare, "show-ref", "--verify", "refs/heads/delete-me"); code == 0 {
		t.Fatal("deleted remote branch remains")
	}
	for _, ref := range []string{"keep", "keep-tag", "main", "refs/remotes/origin/keep"} {
		if got := hostGit(t, dir, "rev-parse", ref); got != want {
			t.Errorf("%s = %s, want %s", ref, got, want)
		}
	}
	for _, ref := range []string{"refs/heads/keep", "refs/heads/main"} {
		if got := hostGit(t, bare, "rev-parse", ref); got != want {
			t.Errorf("remote %s = %s, want %s", ref, got, want)
		}
	}
}
