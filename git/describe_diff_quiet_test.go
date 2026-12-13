package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func hostGitCode(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	// Use /usr/bin/git if present (dev box real git), else fallback to git on PATH.
	bin := "/usr/bin/git"
	if _, err := exec.LookPath(bin); err != nil {
		bin = "git"
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_NOSYSTEM=1")
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("host git %v: %v", args, err)
		}
	}
	return outBuf.String(), errBuf.String(), code
}

func needHostGitBinary(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("/usr/bin/git"); err != nil {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("no host git")
		}
	}
}

// TestDescribeExactMatch covers `git describe --tags --exact-match` against
// host git: lightweight, annotated, annotated-wins, non-exact 128, no-tags 128,
// invalid rev, and --tags filtering.
func TestDescribeExactMatch(t *testing.T) {
	needHostGitBinary(t)
	ctx := context.Background()

	newRepo := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		hostGit(t, dir, "config", "user.email", "t@t")
		hostGit(t, dir, "config", "user.name", "t")
		return dir
	}
	writeFile := func(t *testing.T, dir, name, body string) {
		t.Helper()
		full := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	compare := func(t *testing.T, dir string, args []string) {
		t.Helper()
		nRes, err := Exec(ctx, dir, args)
		if err != nil {
			t.Fatalf("native %v: %v", args, err)
		}
		hOut, hErr, hCode := hostGitCode(t, dir, args...)
		if nRes.Stdout != hOut || nRes.Stderr != hErr || nRes.ExitCode != hCode {
			t.Fatalf("%v: native %+v vs host stdout=%q stderr=%q code=%d", args, nRes, hOut, hErr, hCode)
		}
	}

	t.Run("lightweight", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		hostGit(t, dir, "tag", "v1")
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
		compare(t, dir, []string{"describe", "--tags", "--exact-match"})
		// explicit SHA
		sha := strings.TrimSpace(hostGit(t, dir, "rev-parse", "HEAD"))
		compare(t, dir, []string{"describe", "--tags", "--exact-match", sha})
	})

	t.Run("annotated", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		hostGit(t, dir, "tag", "-a", "v-ann", "-m", "msg")
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
		compare(t, dir, []string{"describe", "--exact-match", "HEAD"})
	})

	t.Run("annotated wins over lightweight", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		hostGit(t, dir, "tag", "a-light")
		hostGit(t, dir, "tag", "-a", "z-annot", "-m", "m")
		// annotated wins even though name sorts later
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
	})

	t.Run("lightweight only without --tags fails", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		hostGit(t, dir, "tag", "light")
		// Without --tags, lightweight is invisible to describe
		compare(t, dir, []string{"describe", "--exact-match", "HEAD"})
		// With --tags it matches
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
	})

	t.Run("non-exact 128", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		hostGit(t, dir, "tag", "v1")
		writeFile(t, dir, "a.txt", "b\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c2")
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD~1"})
	})

	t.Run("no tags 128", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "HEAD"})
	})

	t.Run("invalid rev", func(t *testing.T) {
		dir := newRepo(t)
		writeFile(t, dir, "a.txt", "a\n")
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "c1")
		// With a tag, invalid rev gives "Not a valid object name"
		hostGit(t, dir, "tag", "v1")
		compare(t, dir, []string{"describe", "--tags", "--exact-match", "nosuchrev"})
		// Without any tag, invalid rev gives "No names found"
		dir2 := newRepo(t)
		writeFile(t, dir2, "a.txt", "x\n")
		hostGit(t, dir2, "add", "a.txt")
		hostGit(t, dir2, "commit", "-q", "-m", "c1")
		compare(t, dir2, []string{"describe", "--tags", "--exact-match", "nosuchrev"})
	})
}

// TestDiffQuiet covers `git diff --quiet [--cached] [--ignore-submodules]`
// against host git: exit 0/1, --cached compares index to HEAD, and
// --ignore-submodules ignores gitlink dirt.
func TestDiffQuiet(t *testing.T) {
	needHostGitBinary(t)
	ctx := context.Background()

	newRepo := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		hostGit(t, dir, "config", "user.email", "t@t")
		hostGit(t, dir, "config", "user.name", "t")
		return dir
	}
	compare := func(t *testing.T, dir string, args []string) {
		t.Helper()
		nRes, err := Exec(ctx, dir, args)
		if err != nil {
			t.Fatalf("native %v: %v", args, err)
		}
		hOut, hErr, hCode := hostGitCode(t, dir, args...)
		if nRes.Stdout != hOut || nRes.Stderr != hErr || nRes.ExitCode != hCode {
			t.Fatalf("%v: native %+v vs host stdout=%q stderr=%q code=%d", args, nRes, hOut, hErr, hCode)
		}
		// --quiet must be silent
		if strings.Contains(strings.Join(args, " "), "--quiet") {
			if nRes.Stdout != "" {
				t.Fatalf("--quiet must be silent, got stdout %q", nRes.Stdout)
			}
		}
	}

	t.Run("clean vs dirty", func(t *testing.T) {
		dir := newRepo(t)
		hostGit(t, dir, "config", "user.email", "t@t")
		hostGit(t, dir, "config", "user.name", "t")
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "init")
		compare(t, dir, []string{"diff", "--quiet"})
		compare(t, dir, []string{"diff", "--quiet", "--cached"})
		compare(t, dir, []string{"diff", "--quiet", "--", "a.txt"})
		// dirty worktree
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("b\n"), 0o644)
		compare(t, dir, []string{"diff", "--quiet"})
		compare(t, dir, []string{"diff", "--quiet", "--cached"})
		compare(t, dir, []string{"diff", "--quiet", "--", "a.txt"})
		compare(t, dir, []string{"diff", "--quiet", "--", "other.txt"})
		// stage
		hostGit(t, dir, "add", "a.txt")
		compare(t, dir, []string{"diff", "--quiet"})
		compare(t, dir, []string{"diff", "--quiet", "--cached"})
		compare(t, dir, []string{"diff", "--quiet", "--cached", "--", "a.txt"})
		// commit makes it clean again
		hostGit(t, dir, "commit", "-q", "-m", "c2")
		compare(t, dir, []string{"diff", "--quiet"})
		compare(t, dir, []string{"diff", "--quiet", "--cached"})
	})

	t.Run("ignore-submodules", func(t *testing.T) {
		// superproject with a real submodule
		subDir := t.TempDir()
		hostGit(t, subDir, "init", "-q", "-b", "main")
		hostGit(t, subDir, "config", "user.email", "t@t")
		hostGit(t, subDir, "config", "user.name", "t")
		os.WriteFile(filepath.Join(subDir, "f.txt"), []byte("sub\n"), 0o644)
		hostGit(t, subDir, "add", "f.txt")
		hostGit(t, subDir, "commit", "-q", "-m", "sub init")

		dir := newRepo(t)
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
		hostGit(t, dir, "add", "a.txt")
		hostGit(t, dir, "commit", "-q", "-m", "init")
		hostGit(t, dir, "config", "protocol.file.allow", "always")
		// Add submodule (allow file protocol)
		_, _, code := hostGitCode(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", subDir, "submod")
		if code != 0 {
			t.Fatalf("submodule add failed")
		}
		hostGit(t, dir, "commit", "-q", "-m", "add submodule")
		// Dirty the submodule worktree
		subPath := filepath.Join(dir, "submod", "f.txt")
		if err := os.WriteFile(subPath, []byte("dirty\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		compare(t, dir, []string{"diff", "--quiet"})
		compare(t, dir, []string{"diff", "--quiet", "--ignore-submodules"})
		compare(t, dir, []string{"diff", "--quiet", "--ignore-submodules=all"})
		compare(t, dir, []string{"diff", "--quiet", "--cached", "--ignore-submodules"})
		// Stage a regular file change alongside submodule dirt:
		// --cached + --ignore-submodules should see the staged regular change.
		os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a2\n"), 0o644)
		hostGit(t, dir, "add", "a.txt")
		compare(t, dir, []string{"diff", "--quiet", "--cached", "--ignore-submodules"})
	})
}
