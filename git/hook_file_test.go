package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file with exactly the name of a hook stops the command, in .git/hooks and
// in core.hooksPath, and the message names the way on. A sample does not.
func TestHookFileStopsCommand(t *testing.T) {
	for _, configured := range []bool{false, true} {
		dir := safetyRepo(t)
		mustRealGit(t, dir, "remote", "add", "dest", t.TempDir())
		hooks := filepath.Join(dir, ".git", "hooks")
		if configured {
			hooks = t.TempDir()
			mustRealGit(t, dir, "config", "core.hooksPath", filepath.ToSlash(hooks))
		}
		if err := os.MkdirAll(hooks, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"pre-commit.sample", "pre-commit.bak", "pre-push.sample"} {
			if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "x"); r.ExitCode != 0 {
			t.Fatalf("configured %v: a sample stopped the commit: %+v", configured, r)
		}
		for name, args := range map[string][]string{
			"pre-commit": {"commit", "--allow-empty", "-m", "x"},
			"pre-push":   {"push", "dest", "HEAD"},
		} {
			if err := os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			head := mustRealGit(t, dir, "rev-parse", "HEAD")
			r := safetyExec(t, dir, args...)
			if r.ExitCode == 0 || !strings.Contains(r.Stderr, name) || !strings.Contains(r.Stderr, "git "+args[0]+" --external=true") || !strings.Contains(r.Stderr, "--no-verify") {
				t.Fatalf("configured %v, %s: %+v", configured, name, r)
			}
			if mustRealGit(t, dir, "rev-parse", "HEAD") != head {
				t.Fatalf("%s: the refused command moved HEAD", name)
			}
		}
	}
}
