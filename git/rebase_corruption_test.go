package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initRebaseFixture(t *testing.T, baseContent string) string {
	t.Helper()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(baseContent), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, dir, "add", "f.txt")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "base")
	return dir
}

func TestRebaseRefusesOrMatchesHostGit(t *testing.T) {
	ctx := context.Background()

	// Helper: assert native either matches host git OR returns ErrUnsupported leaving HEAD + worktree untouched.
	checkRebase := func(t *testing.T, dir, target string, allowRefuse bool) {
		t.Helper()
		headBefore, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		statusBefore, _, _ := hostGitCmd(t, dir, "status", "--porcelain")

		res, err := Exec(ctx, dir, []string{"rebase", target})
		if errors.Is(err, ErrUnsupported) {
			if !allowRefuse {
				t.Fatalf("clean disjoint rebase was unexpectedly refused: %v", err)
			}
			headAfter, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
			statusAfter, _, _ := hostGitCmd(t, dir, "status", "--porcelain")
			if headAfter != headBefore || statusAfter != statusBefore {
				t.Fatalf("refused rebase mutated repo: HEAD %q->%q, status %q->%q",
					strings.TrimSpace(headBefore), strings.TrimSpace(headAfter), statusBefore, statusAfter)
			}
			return
		}
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("unexpected exit code %d: %s", res.ExitCode, res.Stderr)
		}
	}

	// 1. Exact supervisor repro: same-line conflict with shifted lines.
	// Base a..e; topic changes c->TOPIC; main adds top1,top2 and changes c->MAIN.
	t.Run("same_line_conflict", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\nc\nd\ne\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nMAIN\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", true)
		got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
		if string(got) != "a\nb\nTOPIC\nd\ne\n" {
			t.Fatalf("same_line_conflict corrupted f.txt:\n got: %q", string(got))
		}
	})

	// 2. Moved lines: main prepends lines, topic changes c->TOPIC.
	t.Run("moved_lines", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\nc\nd\ne\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nc\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		res, err := Exec(ctx, dir, []string{"rebase", "main"})
		if errors.Is(err, ErrUnsupported) {
			return // safe handover to host git
		}
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("unexpected rebase result: res=%+v err=%v", res, err)
		}
		got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
		want := "top1\ntop2\na\nb\nTOPIC\nd\ne\n"
		if string(got) != want {
			t.Fatalf("moved_lines corrupted f.txt:\n got: %q\nwant: %q", string(got), want)
		}
	})

	// 3. Delete/modify conflict.
	t.Run("delete_modify", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		hostGitCmd(t, dir, "rm", "-q", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "delete f")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nmodified\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "modify f")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", true)
		if _, err := os.Stat(filepath.Join(dir, "f.txt")); !os.IsNotExist(err) {
			t.Fatalf("expected f.txt to stay absent on topic after refused rebase")
		}
	})

	// 4. Rename.
	t.Run("rename", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		hostGitCmd(t, dir, "mv", "f.txt", "g.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "rename")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nchanged\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main edit")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", true)
	})

	// 5. Add/add conflict.
	t.Run("add_add", func(t *testing.T) {
		dir := initRebaseFixture(t, "base\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "same.txt"), []byte("topic\n"), 0o644)
		hostGitCmd(t, dir, "add", "same.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add topic")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "same.txt"), []byte("main\n"), 0o644)
		hostGitCmd(t, dir, "add", "same.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "add main")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", true)
	})

	// 6. Mode change.
	t.Run("mode_change", func(t *testing.T) {
		dir := initRebaseFixture(t, "#!/bin/sh\necho hi\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		if err := os.Chmod(filepath.Join(dir, "f.txt"), 0o755); err != nil {
			t.Fatal(err)
		}
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "chmod")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("#!/bin/sh\necho bye\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "edit")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", true)
	})

	// 7. Clean disjoint rebase succeeds and matches host git.
	t.Run("disjoint_clean", func(t *testing.T) {
		dir := initRebaseFixture(t, "base\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "topic.txt"), []byte("topic\n"), 0o644)
		hostGitCmd(t, dir, "add", "topic.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "main.txt"), []byte("main\n"), 0o644)
		hostGitCmd(t, dir, "add", "main.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")
		hostGitCmd(t, dir, "checkout", "-q", "topic")

		checkRebase(t, dir, "main", false)
		for name, want := range map[string]string{"main.txt": "main\n", "topic.txt": "topic\n", "f.txt": "base\n"} {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(got) != want {
				t.Fatalf("%s = %q (err=%v), want %q", name, string(got), err, want)
			}
		}
	})

	// 8. Cherry-pick and revert share applyChunks: must NOT corrupt shifted lines!
	t.Run("cherry_pick_conflict_refused", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\nc\nd\ne\n")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "topic")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		hostGitCmd(t, dir, "checkout", "-q", "main")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nMAIN\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")

		if _, err := Exec(ctx, dir, []string{"cherry-pick", strings.TrimSpace(sha)}); !errors.Is(err, ErrUnsupported) {
			got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
			t.Fatalf("cherry-pick should refuse conflict (ErrUnsupported), got err=%v f.txt=%q", err, string(got))
		}
		got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
		if string(got) != "top1\ntop2\na\nb\nMAIN\nd\ne\n" {
			t.Fatalf("cherry-pick mutated f.txt: %q", string(got))
		}
	})

	t.Run("revert_conflict_refused", func(t *testing.T) {
		dir := initRebaseFixture(t, "a\nb\nc\nd\ne\n")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("a\nb\nTOPIC\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		cmd := exec.Command("git", "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "topic")
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit: %v %s", err, out)
		}
		sha, _, _ := hostGitCmd(t, dir, "rev-parse", "HEAD")
		_ = os.WriteFile(filepath.Join(dir, "f.txt"), []byte("top1\ntop2\na\nb\nMAIN\nd\ne\n"), 0o644)
		hostGitCmd(t, dir, "add", "f.txt")
		hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "main")

		if _, err := Exec(ctx, dir, []string{"revert", strings.TrimSpace(sha)}); !errors.Is(err, ErrUnsupported) {
			got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
			t.Fatalf("revert should refuse conflict (ErrUnsupported), got err=%v f.txt=%q", err, string(got))
		}
		got, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
		if string(got) != "top1\ntop2\na\nb\nMAIN\nd\ne\n" {
			t.Fatalf("revert mutated f.txt: %q", string(got))
		}
	})
}
