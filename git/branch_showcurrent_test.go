package git

import (
	"context"
	"os/exec"
	"testing"
)

// TestNativeBranchShowCurrent pins `git branch --show-current` against
// host git's documented output (branch --show-current prints the branch
// name, nothing on detached HEAD). Exec must be byte-identical to host
// git when host git is present.
func TestNativeBranchShowCurrent(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no host git on PATH")
	}
	ctx := context.Background()
	dir := makeTwoCommitRepo(t)
	setLocalIdentity(t, dir)

	t.Run("on branch", func(t *testing.T) {
		br := currentBranch(t, dir)
		res, err := Exec(ctx, dir, []string{"branch", "--show-current"})
		if err != nil {
			t.Fatalf("branch --show-current: %v", err)
		}
		want := br + "\n"
		if res.Stdout != want {
			t.Errorf("native = %q, want %q (branch %q)", res.Stdout, want, br)
		}
		host := hostGit(t, dir, "branch", "--show-current")
		if res.Stdout != host {
			t.Errorf("native %q != host %q", res.Stdout, host)
		}
		if res.ExitCode != 0 {
			t.Errorf("exit = %d, want 0", res.ExitCode)
		}
	})

	// Move HEAD off the branch and re-check.
	if _, err := Exec(ctx, dir, []string{"checkout", "--detach", "HEAD"}); err != nil {
		// The typed checkout path may not detach; fall back to host git.
		hostGit(t, dir, "checkout", "-q", "--detach", "HEAD")
	}
	t.Run("detached HEAD", func(t *testing.T) {
		res, err := Exec(ctx, dir, []string{"branch", "--show-current"})
		if err != nil {
			t.Fatalf("branch --show-current (detached): %v", err)
		}
		if res.Stdout != "" {
			t.Errorf("native detached = %q, want empty", res.Stdout)
		}
		host := hostGit(t, dir, "branch", "--show-current")
		if res.Stdout != host {
			t.Errorf("native %q != host %q (detached)", res.Stdout, host)
		}
		if res.ExitCode != 0 {
			t.Errorf("detached exit = %d, want 0", res.ExitCode)
		}
	})
}

// TestNativeBranchShowCurrentUnborn checks the unborn-HEAD form: host
// git prints the initial branch name even with no commits.
func TestNativeBranchShowCurrentUnborn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no host git on PATH")
	}
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "featurex")
	res, err := Exec(context.Background(), dir, []string{"branch", "--show-current"})
	if err != nil {
		t.Fatalf("branch --show-current (unborn): %v", err)
	}
	if res.Stdout != "featurex\n" {
		t.Errorf("unborn = %q, want %q", res.Stdout, "featurex\n")
	}
	if h := hostGit(t, dir, "branch", "--show-current"); res.Stdout != h {
		t.Errorf("native %q != host %q (unborn)", res.Stdout, h)
	}
}
