package git

import (
	"errors"
	"os"
	"testing"
)

func TestPushTrackingOptIn(t *testing.T) {
	needHostGitBinary(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo, remote := t.TempDir(), t.TempDir()
	hostGit(t, remote, "init", "-q", "--bare")
	hostGit(t, repo, "init", "-q", "-b", "main")
	hostGit(t, repo, "commit", "-qm", "initial", "--allow-empty")
	hostGit(t, repo, "remote", "add", "origin", remote)
	// Existing Go callers can still publish a branch with no upstream.
	opts := PushOptions{RepoPath: repo}
	if _, err := Push(opts); err != nil {
		t.Fatal(err)
	}
	if got := hostGit(t, remote, "rev-parse", "refs/heads/main"); got != hostGit(t, repo, "rev-parse", "HEAD") {
		t.Fatal(got)
	}
	opts.SetUpstream = true
	var missing *NoUpstreamError
	if _, err := Push(opts); !errors.As(err, &missing) || missing.Branch != "main" || missing.Remote != "origin" {
		t.Fatalf("expected missing upstream for origin main, got %v", err)
	}
	opts.Branch = "main:review/topic"
	hostGit(t, repo, "commit", "-qm", "ahead", "--allow-empty")
	hostGit(t, repo, "push", "origin", "HEAD:review/topic")
	hostGit(t, repo, "reset", "--hard", "HEAD^")
	if _, err := Push(opts); err == nil {
		t.Fatal("non-fast-forward push succeeded")
	}
	if _, ok, err := ConfigGet(repo, "branch.main.remote"); err != nil || ok {
		t.Fatalf("unexpected tracking after failed push: found=%v err=%v", ok, err)
	}
	opts.Force = true
	if _, err := Push(opts); err != nil {
		t.Fatal(err)
	}
	if got := hostGit(t, repo, "config", "branch.main.merge"); got != "refs/heads/review/topic\n" {
		t.Fatal(got)
	}
}
