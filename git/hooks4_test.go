package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmptyCommandLineNameRefusesCommit(t *testing.T) {
	dir := safetyRepo(t)
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "")
	}
	mustRealGit(t, dir, "config", "user.name", "Configured")
	mustRealGit(t, dir, "config", "user.email", "configured@example.invalid")
	before := mustRealGit(t, dir, "rev-parse", "HEAD")
	args := []string{"-c", "user.name=", "commit", "--allow-empty", "-m", "must fail"}
	_, hostErr := runRealGit(t, dir, args...)
	hostCode := hook4ExitCode(t, hostErr)
	if hostCode == 0 {
		t.Fatal("host git accepted empty user.name")
	}
	res := safetyExec(t, dir, args...)
	if res.ExitCode != hostCode {
		t.Fatalf("native exit %d, host exit %d: %s", res.ExitCode, hostCode, res.Stderr)
	}
	if got := mustRealGit(t, dir, "rev-parse", "HEAD"); got != before {
		t.Fatalf("rejected commit moved HEAD: %s -> %s", before, got)
	}
}

func TestHookLimitRefusesOnlyGuardedCommand(t *testing.T) {
	dir := safetyRepo(t)
	mustRealGit(t, dir, "config", "user.name", "Test")
	mustRealGit(t, dir, "config", "user.email", "test@example.invalid")
	mark := filepath.Join(t.TempDir(), "hook-mark")
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", "pre-commit"), []byte("#!/bin/sh\necho reached >> '"+mark+"'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	args := []string{"commit", "--allow-empty", "-m", "test"}
	refused, err := Exec(WithHookLimit(t.Context()), dir, args)
	if err != nil || refused.ExitCode == 0 || !strings.Contains(refused.Stderr, "hook") {
		t.Fatalf("guarded commit = %+v, %v", refused, err)
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatalf("guarded hook ran: %v", err)
	}
	allowed, err := Exec(t.Context(), dir, args)
	if err != nil || allowed.ExitCode != 0 {
		t.Fatalf("ordinary commit = %+v, %v", allowed, err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("ordinary hook did not run: %v", err)
	}
}

func TestSubmodulePostCheckoutFailureContinuesSiblings(t *testing.T) {
	root := safetyRepo(t)
	for _, name := range []string{"one", "two"} {
		child := setupTestRepo(t)
		mustRealGit(t, root, "-c", "protocol.file.allow=always", "submodule", "add", "-q", child, name)
	}
	mustRealGit(t, root, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "-qm", "submodules")
	hooks := t.TempDir()
	if err := os.WriteFile(filepath.Join(hooks, "post-checkout"), []byte("#!/bin/sh\ncase $PWD in */one) echo first-hook-refused >&2; exit 1;; esac\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "global"))
	mustRealGit(t, root, "config", "--global", "core.hooksPath", hooks)
	for _, engine := range []string{"host", "native"} {
		dst := t.TempDir()
		mustRealGit(t, root, "-c", "core.hooksPath="+os.DevNull, "clone", "-q", root, dst)
		var code int
		if engine == "host" {
			_, err := runRealGit(t, dst, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
			code = hook4ExitCode(t, err)
		} else {
			res := safetyExec(t, dst, "-c", "protocol.file.allow=always", "submodule", "update", "--init")
			code = res.ExitCode
		}
		if code != 1 {
			t.Fatalf("%s exit = %d, want 1", engine, code)
		}
		if _, err := os.Stat(filepath.Join(dst, "two", "hello.txt")); err != nil {
			// setupTestRepo's tracked file may differ; require a populated checkout.
			entries, readErr := os.ReadDir(filepath.Join(dst, "two"))
			if readErr != nil || len(entries) <= 1 {
				t.Fatalf("%s skipped second submodule: %v (%v)", engine, err, readErr)
			}
		}
		if data, err := os.ReadFile(filepath.Join(dst, "two", ".git")); err != nil || !strings.Contains(string(data), "gitdir:") {
			t.Fatalf("%s did not check out second submodule: %v", engine, err)
		}
	}
}

func hook4ExitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode()
	}
	t.Fatal(err)
	return -1
}
