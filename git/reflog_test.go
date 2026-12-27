package git

import (
	"context"
	"github.com/go-git/go-git/v5/plumbing"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResetCommitReflog(t *testing.T) {
	root := t.TempDir()
	hostGit(t, root, "init", "-q", "-b", "main")
	for _, args := range [][]string{{"commit", "--allow-empty", "-m", "one"}, {"commit", "--allow-empty", "-m", "two"}, {"reset", "--hard", "HEAD^"}} {
		res, err := Exec(context.Background(), root, args)
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("%v: %v %v", args, res, err)
		}
	}
	for _, ref := range []string{"HEAD", "main"} {
		got := hostGit(t, root, "reflog", "show", "--format=%gs", ref)
		if strings.TrimSpace(got) != "reset: moving to HEAD^\ncommit: two\ncommit (initial): one" {
			t.Errorf("%s: %q", ref, got)
		}
	}
}

func TestOperationLogSubjects(t *testing.T) {
	root := t.TempDir()
	hostGit(t, root, "init", "-q", "-b", "main")
	write(t, root, "a", "a")
	hostGit(t, root, "add", ".")
	hostGit(t, root, "commit", "-qm", "base")
	run := func(args ...string) {
		t.Helper()
		r, e := Exec(context.Background(), root, args)
		if e != nil || r.ExitCode != 0 {
			t.Fatalf("%v: %v %v", args, r, e)
		}
	}
	check := func(ref, want string) {
		t.Helper()
		if got := strings.TrimSpace(hostGit(t, root, "reflog", "-1", "--format=%gs", ref)); got != want {
			t.Errorf("%s = %q, want %s", ref, got, want)
		}
	}
	run("checkout", "-b", "new")
	check("new", "branch: Created from HEAD")
	run("checkout", "main")
	run("branch", "topic")
	check("topic", "branch: Created from HEAD")
	hostGit(t, root, "checkout", "-q", "topic")
	write(t, root, "b", "b")
	hostGit(t, root, "add", ".")
	hostGit(t, root, "commit", "-qm", "extra")
	hostGit(t, root, "checkout", "-q", "main")
	run("merge", "topic")
	check("HEAD", "merge topic: Fast-forward")
	hostGit(t, root, "reset", "--hard", "HEAD^")
	run("cherry-pick", "topic")
	check("main", "cherry-pick: extra")
	write(t, root, "a", "dirty")
	run("stash")
	check("HEAD", "reset: moving to HEAD")
	hostGit(t, root, "remote", "add", "origin", root)
	run("fetch", "origin")
	check("refs/remotes/origin/topic", "fetch origin: storing head")
}

func TestSameTipLogsAndSkippedStash(t *testing.T) {
	dir := t.TempDir()
	hostGit(t, dir, "init", "-qb", "main")
	write(t, dir, "file", "base")
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "base")
	hostGit(t, dir, "update-index", "--skip-worktree", "file")
	write(t, dir, "file", "local")
	write(t, dir, "new", "staged")
	hostGit(t, dir, "add", "new")
	res, err := Exec(context.Background(), dir, []string{"stash"})
	if err != nil || res.ExitCode != 0 {
		t.Errorf("stash: %v %v", res, err)
	} else if got := hostGit(t, dir, "show", "stash:file"); strings.TrimSpace(got) != "base" {
		t.Error(got)
	}
	if b, e := os.ReadFile(filepath.Join(dir, "file")); e != nil || string(b) != "local" {
		t.Fatal(string(b), e)
	}
	res, err = Exec(context.Background(), dir, []string{"reset", "--soft", "HEAD"})
	if err != nil || res.ExitCode != 0 {
		t.Fatal(res, err)
	}
	if got := strings.TrimSpace(hostGit(t, dir, "reflog", "--format=%gs", "main")); got != "commit (initial): base" {
		t.Error(got)
	}
}
func TestCheckoutRefusesObstructedHeadLog(t *testing.T) {
	dir := t.TempDir()
	hostGit(t, dir, "init", "-qb", "main")
	hostGit(t, dir, "commit", "--allow-empty", "-qm", "base")
	write(t, dir, ".git/logs/HEAD.lock", "locked")
	res, e := Exec(context.Background(), dir, []string{"checkout", "-b", "other"})
	if e == nil && res.ExitCode == 0 {
		t.Error("accepted locked log")
	}
	if got := strings.TrimSpace(hostGit(t, dir, "symbolic-ref", "--short", "HEAD")); got != "main" {
		t.Error(got)
	}
}

func TestGlobalReflogSetting(t *testing.T) {
	dir := t.TempDir()
	settings := t.TempDir()
	write(t, settings, "config", "[core]\nlogAllRefUpdates = false\n")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(settings, "config"))
	hostGit(t, dir, "init", "-qb", "main")
	hostGit(t, dir, "config", "--unset", "core.logAllRefUpdates")
	r, e := Exec(context.Background(), dir, []string{"commit", "--allow-empty", "-m", "one"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if _, e := os.Stat(filepath.Join(dir, ".git/logs/HEAD")); !os.IsNotExist(e) {
		t.Error("unexpected HEAD log", e)
	}
}

func TestPublishPreservesConcurrentLogAppend(t *testing.T) {
	dir := safetyRepo(t)
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, ".git")
	publish, release, err := prepareRefLog(context.Background(), repo, base, plumbing.HEAD, head.Hash(), "ours")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	mustRealGit(t, dir, "-c", "user.name=peer", "-c", "user.email=p@e", "commit", "--allow-empty", "-qm", "peer")
	if err := publish(head.Hash()); err != nil {
		t.Fatal(err)
	}
	if got := mustRealGit(t, dir, "reflog", "--format=%gs"); !strings.Contains(got, "commit: peer") {
		t.Fatal(got)
	}
}
