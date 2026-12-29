package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func lastWrite(t *testing.T, dir, name, data string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestLastPushClone(t *testing.T) {
	d := setupTestRepo(t)
	t.Chdir(d)
	child := filepath.Join(d, "copy")
	if _, err := Clone(CloneOptions{URL: ".", Path: child}); err != nil {
		t.Fatal(err)
	}
	runHostApply(t, child, "-c", "user.name=Tester", "-c", "user.email=test@example.invalid", "commit", "--allow-empty", "-m", "next")
	before := runHostApply(t, d, "rev-parse", "HEAD")
	for _, hook := range []bool{false, true} {
		if hook {
			lastWrite(t, d, ".git/hooks/update", "#!/bin/sh\nexit 1\n")
		}
		t.Chdir(child)
		if _, err := Push(PushOptions{RepoPath: child, RunHooks: true}); err == nil {
			t.Errorf("push succeeded, hook=%v origin=%s", hook, runHostApply(t, child, "remote", "get-url", "origin"))
		} else if hook && !strings.Contains(err.Error(), "update hook") || !hook && !strings.Contains(err.Error(), "rejected") {
			t.Errorf("hook=%v: %v", hook, err)
		}
		if runHostApply(t, d, "rev-parse", "HEAD") != before {
			t.Fatal("destination changed")
		}
	}
}

func TestLastOriginStart(t *testing.T) {
	src := setupTestRepo(t)
	clone := filepath.Join(t.TempDir(), "child")
	if _, e := Clone(CloneOptions{URL: src, Path: clone}); e != nil {
		t.Fatal(e)
	}
	r, e := Exec(t.Context(), clone, []string{"checkout", "-b", "topic", "origin"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	if name := strings.TrimSpace(runHostApply(t, clone, "rev-parse", "--symbolic-full-name", "@{u}")); name != "refs/remotes/origin/master" {
		t.Error(name)
	}
}

func TestLastCloneHelperRefused(t *testing.T) {
	// An occupied directory keeps the test offline even without the protocol guard.
	d := t.TempDir()
	lastWrite(t, d, "stay", "original")
	if _, e := Clone(CloneOptions{URL: "ext::unsupported", Path: d}); e == nil || !strings.Contains(e.Error(), "nothing was changed") {
		t.Errorf("expected helper refusal, got %v", e)
	}
}
