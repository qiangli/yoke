package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A failing hook stops pre-commit and pre-push without moving HEAD, in
// .git/hooks and in core.hooksPath; an unsupported write hook (such as
// reference-transaction) refuses clearly and names bashy git --external.
// A sample file never stops the command.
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
			script := "#!/bin/sh\necho hook-ran-" + name + " >&2\nexit 1\n"
			if err := os.WriteFile(filepath.Join(hooks, name), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			head := mustRealGit(t, dir, "rev-parse", "HEAD")
			r := safetyExec(t, dir, args...)
			if r.ExitCode == 0 {
				t.Fatalf("configured %v, %s: expected non-zero exit, got %+v", configured, name, r)
			}
			if mustRealGit(t, dir, "rev-parse", "HEAD") != head {
				t.Fatalf("%s: the failed hook moved HEAD", name)
			}
			_ = os.Remove(filepath.Join(hooks, name))
		}
		// Unsupported write hooks still refuse before mutating HEAD and name bashy git --external.
		if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		head := mustRealGit(t, dir, "rev-parse", "HEAD")
		r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "x")
		if r.ExitCode == 0 || !strings.Contains(r.Stderr, "reference-transaction") || !strings.Contains(r.Stderr, "bashy git --external") {
			t.Fatalf("configured %v, reference-transaction: %+v", configured, r)
		}
		if mustRealGit(t, dir, "rev-parse", "HEAD") != head {
			t.Fatalf("reference-transaction: refused command moved HEAD")
		}
	}
}
