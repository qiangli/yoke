package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initSimpleRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	for name, body := range files {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hostGitCmd(t, dir, "add", ".")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "base")
	return dir
}

func TestNativeRebaseAlwaysHandsOverToHostGit(t *testing.T) {
	ctx := context.Background()
	dir := initSimpleRepo(t, map[string]string{"f.txt": "base\n"})
	hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
	_ = os.WriteFile(filepath.Join(dir, "t.txt"), []byte("topic\n"), 0o644)
	hostGitCmd(t, dir, "add", "t.txt")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
	hostGitCmd(t, dir, "checkout", "-q", "main")
	_ = os.WriteFile(filepath.Join(dir, "m.txt"), []byte("main\n"), 0o644)
	hostGitCmd(t, dir, "add", "m.txt")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
	hostGitCmd(t, dir, "checkout", "-q", "topic")

	headBefore, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
	if _, err := Exec(ctx, dir, []string{"rebase", "main"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("native rebase must return ErrUnsupported, got %v", err)
	}
	headAfter, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
	if headAfter != headBefore {
		t.Fatalf("native rebase moved HEAD: %q -> %q", headBefore, headAfter)
	}
}

func TestCherryPickAndRevertSafety(t *testing.T) {
	ctx := context.Background()

	assertUntouched := func(t *testing.T, dir string, args []string) {
		t.Helper()
		headBefore, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		statusBefore, _, _ := hostGitCmd(t, dir, "status", "--porcelain")
		if _, err := Exec(ctx, dir, args); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%v: expected ErrUnsupported, got %v", args, err)
		}
		headAfter, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		statusAfter, _, _ := hostGitCmd(t, dir, "status", "--porcelain")
		if headAfter != headBefore || statusAfter != statusBefore {
			t.Fatalf("%v mutated repo: HEAD %q->%q, status %q->%q", args, headBefore, headAfter, statusBefore, statusAfter)
		}
	}

	// Setup a repo with a topic commit adding regular, exec, and symlink variants.
	for _, op := range []string{"cherry-pick", "revert"} {
		t.Run(op+"_dirty_tracked", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"a.txt": "base\n", "other.txt": "ok\n"})
			_ = os.WriteFile(filepath.Join(dir, "other.txt"), []byte("changed\n"), 0o644)
			hostGitCmd(t, dir, "add", "other.txt")
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "edit other")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			_ = os.WriteFile(filepath.Join(dir, "a.txt"), []byte("dirty\n"), 0o644)
			assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
		})

		t.Run(op+"_staged_new", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"a.txt": "base\n"})
			_ = os.WriteFile(filepath.Join(dir, "other.txt"), []byte("other\n"), 0o644)
			hostGitCmd(t, dir, "add", "other.txt")
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add other")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			_ = os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("keep\n"), 0o644)
			hostGitCmd(t, dir, "add", "staged.txt")
			assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
		})

		t.Run(op+"_untracked_collision", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"a.txt": "base\n"})
			hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
			_ = os.WriteFile(filepath.Join(dir, "new.txt"), []byte("from topic\n"), 0o644)
			hostGitCmd(t, dir, "add", "new.txt")
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add new")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			if op == "cherry-pick" {
				hostGitCmd(t, dir, "checkout", "-q", "main")
				_ = os.WriteFile(filepath.Join(dir, "new.txt"), []byte("untracked\n"), 0o644)
				assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
			}
		})

		t.Run(op+"_exec_bit", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"a.txt": "base\n"})
			hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
			_ = os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\necho hi\n"), 0o755)
			// Windows cannot express the executable bit through WriteFile.
			if _, stderr, code := hostGitCmd(t, dir, "add", "--chmod=+x", "run.sh"); code != 0 {
				t.Fatalf("stage executable: %s", stderr)
			}
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add exec")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			if op == "cherry-pick" {
				hostGitCmd(t, dir, "checkout", "-q", "main")
			}
			assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
		})

		t.Run(op+"_symlink", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"a.txt": "base\n"})
			hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
			if err := os.Symlink("a.txt", filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			hostGitCmd(t, dir, "add", "link")
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add symlink")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			if op == "cherry-pick" {
				hostGitCmd(t, dir, "checkout", "-q", "main")
			}
			assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
		})
	}

	// Same-line conflict with shifted lines must still be refused for cherry-pick and revert.
	t.Run("cherry_pick_conflict_refused", func(t *testing.T) {
		dir := initSimpleRepo(t, map[string]string{"f.txt": "a\nb\nc\nd\ne\n"})
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nMAIN\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
		assertUntouched(t, dir, []string{"cherry-pick", strings.TrimSpace(sha)})
	})

	t.Run("revert_conflict_refused", func(t *testing.T) {
		dir := initSimpleRepo(t, map[string]string{"f.txt": "a\nb\nc\nd\ne\n"})
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nMAIN\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
		assertUntouched(t, dir, []string{"revert", strings.TrimSpace(sha)})
	})

	// Trailing newline added/removed must hand over to host git (ErrUnsupported).
	for _, op := range []string{"cherry-pick", "revert"} {
		t.Run(op+"_eof_newline_removed", func(t *testing.T) {
			dir := initSimpleRepo(t, map[string]string{"f.txt": "a\nb\n"})
			hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
			_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb"), 0o644)
			hostGitCmd(t, dir, "add", "f.txt")
			hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "drop newline")
			sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			if op == "cherry-pick" {
				hostGitCmd(t, dir, "checkout", "-q", "main")
			}
			assertUntouched(t, dir, []string{op, strings.TrimSpace(sha)})
		})
	}
}
