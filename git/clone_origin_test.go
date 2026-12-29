package git

import (
	"os"
	"path/filepath"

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
		} else {
			t.Log(err)
		}
		if runHostApply(t, d, "rev-parse", "HEAD") != before {
			t.Fatal("destination changed")
		}
	}
}
