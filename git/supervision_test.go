package git

import (
	"github.com/go-git/go-git/v5/plumbing"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutEnvironmentForms(t *testing.T) {
	dir := safetyRepo(t)
	for _, key := range []string{"GIT_DIR", "GIT_INDEX_FILE", "GIT_WORK_TREE"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, t.TempDir())
			if _, e := RevParse(RevParseOptions{RepoPath: dir}); e == nil || !strings.Contains(e.Error(), key) {
				t.Fatal("dirty rev-parse accepted override", e)
			}
			for _, args := range [][]string{{"--", "hello.txt"}, {"hello.txt"}, {"HEAD", "--", "hello.txt"}, {"-b", "bad"}, {"master"}, {"--detach"}} {
				res, e := CheckoutArgs(dir, args)
				if e != nil || res.ExitCode == 0 || !strings.Contains(res.Stderr, key) {
					t.Fatal(args, res, e)
				}
			}
		})
	}
}
func TestHookIndexAndDiscovery(t *testing.T) {
	dir := safetyRepo(t)
	t.Run("hook index", func(t *testing.T) {
		t.Setenv("GIT_INDEX_FILE", "temporary-index")
		for _, args := range [][]string{{"rev-parse", "HEAD"}, {"config", "core.bare"}, {"log", "-1", "--format=%H"}, {"stash", "list"}, {"diff", "--cached"}} {
			r := safetyExec(t, dir, args...)
			if (r.ExitCode != 0) != (args[0] == "diff") {
				t.Fatal(args, r)
			}
		}
	})
	sub := filepath.Join(dir, "sub")
	if e := os.Mkdir(sub, 0755); e != nil {
		t.Fatal(e)
	}
	t.Setenv("GIT_CEILING_DIRECTORIES", dir)
	if r := safetyExec(t, sub, "rev-parse", "HEAD"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	if r := safetyExec(t, dir, "rev-parse", "HEAD"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}
func TestConfigUserIncludes(t *testing.T) {
	dir := safetyRepo(t)
	home := os.Getenv("HOME")
	write(t, home, "settings", "[user]\n name = included\n")
	branch := strings.TrimSpace(mustRealGit(t, dir, "branch", "--show-current"))
	for _, cond := range []string{"include", "includeIf \"gitdir:" + filepath.ToSlash(filepath.Join(dir, ".git")) + "\"", "includeIf \"gitdir/i:" + strings.ToUpper(filepath.ToSlash(filepath.Join(dir, ".git"))) + "\"", "includeIf \"onbranch:" + branch + "\""} {
		write(t, home, ".gitconfig", "[include]\n path = missing\n["+cond+"]\n path = settings\n[includeIf \"onbranch:absent\"]\n path = missing-again\n")
		got, ok, e := ConfigGet(dir, "user.name")
		if e != nil || !ok || got != "included" {
			t.Fatal(cond, got, e)
		}
	}
}
func TestHookDevNullAndUnconfiguredFilter(t *testing.T) {
	dir := safetyRepo(t)
	mustRealGit(t, dir, "config", "core.hooksPath", os.DevNull)
	write(t, dir, ".gitattributes", "hello.txt filter=absent\n")
	if r := safetyExec(t, dir, "add", "hello.txt"); r.ExitCode != 0 {
		t.Fatal(r)
	}
	if r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "empty"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}
func TestLsremoteLocalTargets(t *testing.T) {
	dir, bare, _ := bareRemoteFixture(t)
	linked := filepath.Join(t.TempDir(), "linked")
	hostGit(t, dir, "worktree", "add", "-qb", "linked", linked)
	hostGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/heads/main")
	hostGit(t, dir, "remote", "add", "origin", linked)
	for _, target := range []string{bare, linked, ""} {
		args := []string{"ls-remote", "-q", "--symref"}
		if target != "" {
			args = append(args, target)
		}
		want := hostGit(t, dir, args...)
		got := safetyExec(t, dir, args...)
		if got.ExitCode != 0 || got.Stdout != want {
			t.Fatalf("%q: %+v want %q", target, got, want)
		}
	}
}
func TestPushReceiveHooksAndCheckedOutBranch(t *testing.T) {
	src := safetyRepo(t)
	dst := filepath.Join(t.TempDir(), "receiver")
	mustRealGit(t, src, "clone", "-q", src, dst)
	mustRealGit(t, src, "remote", "add", "dest", dst)
	mustRealGit(t, dst, "config", "receive.denyCurrentBranch", "ignore")
	before := mustRealGit(t, dst, "rev-parse", "HEAD")
	mustRealGit(t, src, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "--allow-empty", "-qm", "new")
	for _, name := range []string{"pre-receive", "update", "post-receive", "post-update", "reference-transaction", "proc-receive"} {
		path := filepath.Join(dst, ".git", "hooks", name)
		if e := os.WriteFile(path, []byte("#!/bin/sh\nexit 1\n"), 0755); e != nil {
			t.Fatal(e)
		}
		_, e := Push(PushOptions{RepoPath: src, Remote: "dest"})
		if e == nil || !strings.Contains(e.Error(), name) {
			t.Fatal(name, e)
		}
		if _, e := Push(PushOptions{RepoPath: src, Remote: dst}); e == nil || !strings.Contains(e.Error(), name) {
			t.Fatal("path push", name, e)
		}
		if got := mustRealGit(t, dst, "rev-parse", "HEAD"); got != before {
			t.Fatal("receiver moved")
		}
		if e = os.Remove(path); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := Push(PushOptions{RepoPath: src, Remote: "dest"}); e != nil {
		t.Fatal(e)
	}
	if mustRealGit(t, dst, "rev-parse", "HEAD") != mustRealGit(t, src, "rev-parse", "HEAD") {
		t.Fatal("receiver did not advance")
	}
}
func TestCommitReplacementLocks(t *testing.T) {
	dir := safetyRepo(t)
	repo, e := openRepo(dir)
	if e != nil {
		t.Fatal(e)
	}
	wt, _ := repo.Worktree()
	for _, name := range []string{"index", "ORIG_HEAD"} {
		var finish func(bool) error
		if name == "index" {
			release, e := lockWriteIndex(repo, wt)
			if e != nil {
				t.Fatal(e)
			}
			idx, e := repo.Storer.Index()
			if e != nil {
				t.Fatal(e)
			}
			if e = repo.Storer.SetIndex(idx); e != nil {
				t.Fatal(e)
			}
			finish = func(ok bool) (err error) { release(ok, &err); return }
		}
		if name == "ORIG_HEAD" {
			finish, e = prepareOrigHead(repo, plumbing.ZeroHash)
			if e != nil {
				t.Fatal(e)
			}
		}
		path := filepath.Join(dir, ".git", name+".lock")
		if e = os.Rename(path, path+".original"); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(path, []byte("replacement"), 0600); e != nil {
			t.Fatal(e)
		}
		if e = finish(true); e == nil {
			t.Fatal("published replacement", name)
		}
		if b, e := os.ReadFile(path); e != nil || string(b) != "replacement" {
			t.Fatal(name, e)
		}
	}
}
