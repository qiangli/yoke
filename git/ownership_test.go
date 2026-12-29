package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ownershipFixture(t *testing.T) (string, string) {
	t.Helper()
	d := setupTestRepo(t)
	d, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	global := filepath.Join(t.TempDir(), "global")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	runHostApply(t, d, "config", "safe.directory", "*")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "true")
	return d, global
}

func ownerCommand(t *testing.T, d string, code int, args ...string) string {
	t.Helper()
	r, err := Exec(t.Context(), d, args)
	if err != nil || r.ExitCode != code || code == 128 && !strings.Contains(r.Stderr, "detected dubious ownership") {
		t.Fatalf("%v: %+v %v, want %d", args, r, err, code)
	}
	return r.Stderr
}

func TestRepositoryOwnership(t *testing.T) {
	d, global := ownershipFixture(t)
	for _, tc := range []struct {
		name   string
		code   int
		values []string
	}{
		{"local ignored", 128, nil}, {"wrong", 128, []string{d + "x"}},
		{"exact", 0, []string{d}}, {"any", 0, []string{"*"}},
		{"children", 0, []string{filepath.Dir(d) + "/*"}}, {"self excluded", 128, []string{d + "/*"}},
		{"reset", 128, []string{"*", ""}}, {"after reset", 0, []string{"*", "", d}}, {"multiple", 0, []string{d, filepath.Dir(d)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			for _, v := range tc.values {
				args = append(args, "-c", "safe.directory="+v)
			}
			args = append(args, "status", "--porcelain")
			_, _, code := hostGitCode(t, d, args...)
			if code != tc.code {
				t.Fatalf("host git %d want %d", code, tc.code)
			}
			ownerCommand(t, d, tc.code, args...)
		})
	}
	t.Run("system global and include", func(t *testing.T) {
		t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
		t.Setenv("GIT_CONFIG_SYSTEM", global+".system")
		write(t, filepath.Dir(global), "global.system", "[safe]\n directory = *\n")
		ownerCommand(t, d, 0, "status")
		write(t, filepath.Dir(global), "global", "[safe]\n directory =\n other = "+filepath.ToSlash(d)+"\n")
		ownerCommand(t, d, 128, "status")
		write(t, filepath.Dir(global), "included", "[safe]\n directory = "+filepath.ToSlash(d)+"\n")
		write(t, filepath.Dir(global), "global", "[include]\n path = included\n")
		ownerCommand(t, d, 0, "status")
	})
	t.Run("environment", func(t *testing.T) {
		t.Setenv("GIT_CONFIG_COUNT", "1")
		t.Setenv("GIT_CONFIG_KEY_0", "safe.directory")
		t.Setenv("GIT_CONFIG_VALUE_0", d)
		ownerCommand(t, d, 0, "status")
		t.Setenv("GIT_CONFIG_PARAMETERS", "'safe.directory'=''")
		ownerCommand(t, d, 128, "status")
		ownerCommand(t, d, 0, "-c", "safe.directory="+d, "status")
	})
}

func TestOwnershipAdvice(t *testing.T) {
	d, g := ownershipFixture(t)
	write(t, filepath.Dir(g), "global", "# preserve\n[safe]\n directory = /other\n")
	msg := ownerCommand(t, d, 128, "status")
	if !strings.Contains(msg, "bashy git config --global --add safe.directory "+filepath.ToSlash(d)+"\n") {
		t.Fatal(msg)
	}
	ownerCommand(t, d, 0, "config", "--global", "--add", "safe.directory", d)
	ownerCommand(t, d, 0, "status")
	if got := runHostApply(t, d, "config", "--global", "--get-all", "safe.directory"); got != "/other\n"+d+"\n" {
		t.Fatal(got)
	}
	ownerCommand(t, d, 0, "config", "--global", "--add", "safe.directory", "")
	ownerCommand(t, d, 128, "status")
}

func TestOwnershipBeforeHooks(t *testing.T) {
	d, _ := ownershipFixture(t)
	lastWrite(t, d, ".git/hooks/pre-commit", "#!/bin/sh\necho ran > ran\nexit 1\n")
	ownerCommand(t, d, 128, "commit", "--allow-empty", "-m", "check")
	if _, err := os.Stat(filepath.Join(d, "ran")); !os.IsNotExist(err) {
		t.Fatal("hook ran")
	}
}

func TestOwnershipSelection(t *testing.T) {
	d, _ := ownershipFixture(t)
	outside := t.TempDir()
	ownerCommand(t, outside, 128, "-C", d, "log")
	ownerCommand(t, outside, 128, "--git-dir="+filepath.Join(d, ".git"), "--work-tree="+d, "rev-parse", "HEAD")
	ownerCommand(t, outside, 128, "clone", "--local", d, "copy")
	if _, err := os.Stat(filepath.Join(outside, "copy")); !os.IsNotExist(err) {
		t.Fatal("created clone")
	}
	ownerCommand(t, outside, 0, "-c", "safe.directory="+filepath.Join(d, ".git"), "clone", "--local", d, "copy")
	target := filepath.Join(outside, "copy")
	target, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"origin", d, "file:///" + strings.TrimPrefix(filepath.ToSlash(d), "/")} {
		ownerCommand(t, target, 128, "-c", "safe.directory="+target, "fetch", source)
		ownerCommand(t, target, 0, "-c", "safe.directory="+target, "-c", "safe.directory="+filepath.Join(d, ".git"), "fetch", source)
	}
}

func TestOwnershipLinkedAndBare(t *testing.T) {
	d := setupTestRepo(t)
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	linked, bare := filepath.Join(parent, "linked"), filepath.Join(parent, "bare")
	runHostApply(t, d, "worktree", "add", "--detach", linked)
	runHostApply(t, d, "clone", "--bare", d, bare)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "true")
	for _, root := range []string{linked, bare} {
		ownerCommand(t, root, 128, "-c", "safe.directory="+d, "rev-parse", "HEAD")
		ownerCommand(t, root, 0, "-c", "safe.directory="+root, "rev-parse", "HEAD")
	}
}

func TestOwnershipRelativeRemote(t *testing.T) {
	d, _ := ownershipFixture(t)
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "false")
	target := filepath.Join(filepath.Dir(d), "consumer")
	runHostApply(t, d, "clone", d, target)
	runHostApply(t, target, "remote", "set-url", "origin", "../"+filepath.Base(d))
	t.Setenv("GIT_TEST_ASSUME_DIFFERENT_OWNER", "true")
	ownerCommand(t, target, 128, "-c", "safe.directory="+target, "fetch", "origin")
	ownerCommand(t, target, 0, "-c", "safe.directory="+target, "-c", "safe.directory="+filepath.Join(d, ".git"), "fetch", "origin")
}

func TestOwnershipQuotedAdvice(t *testing.T) {
	d, _ := ownershipFixture(t)
	name := filepath.Join(filepath.Dir(d), "a b's")
	if err := os.Rename(d, name); err != nil {
		t.Fatal(err)
	}
	msg := ownerCommand(t, name, 128, "status")
	if !strings.Contains(msg, "bashy git config --global --add safe.directory '"+strings.ReplaceAll(filepath.ToSlash(name), "'", "'\\''")+"'\n") {
		t.Fatal(msg)
	}
	ownerCommand(t, name, 0, "config", "--global", "--add", "safe.directory", name)
	ownerCommand(t, name, 0, "status")
}

func TestOwnershipTyped(t *testing.T) {
	d, _ := ownershipFixture(t)
	if _, _, err := Status(d); err == nil || !strings.Contains(err.Error(), "detected dubious ownership") {
		t.Errorf("status: %v", err)
	}
	if _, err := Add(AddOptions{RepoPath: d, All: true}); err == nil || !strings.Contains(err.Error(), "detected dubious ownership") {
		t.Errorf("add: %v", err)
	}
	if _, err := OpenRepository(d); err == nil || !strings.Contains(err.Error(), "detected dubious ownership") {
		t.Errorf("open: %v", err)
	}
	ownerCommand(t, d, 0, "-c", "safe.directory="+d, "remote", "-v")
	ownerCommand(t, d, 0, "config", "--global", "--add", "safe.directory", d)
	if _, _, err := Status(d); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(AddOptions{RepoPath: d, All: true}); err != nil {
		t.Fatal(err)
	}
}
