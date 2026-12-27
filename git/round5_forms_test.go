package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func round5Run(t *testing.T, dir string, args ...string) *ExecResult {
	t.Helper()
	res, err := Exec(context.Background(), dir, args)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %+v, %v", args, res, err)
	}
	return res
}

func round5File(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func round5Repo(t *testing.T) string {
	t.Helper()
	t.Setenv("LC_ALL", "C")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	dir := t.TempDir()
	round5Run(t, dir, "init", "-q", "-b", "main")
	round5File(t, dir, "hello.txt", "hello\n")
	round5File(t, dir, "d/base", "base\n")
	round5Run(t, dir, "add", ".")
	round5Run(t, dir, "commit", "-qm", "base")
	return dir
}

func TestRound5StatusLongAndExcludes(t *testing.T) {
	dir := round5Repo(t)
	round5File(t, dir, "hello.txt", "changed\n")
	round5File(t, dir, "d/new file", "new\n")
	round5File(t, dir, "d/ü", "new\n")
	round5Run(t, dir, "add", "d/new file")
	sub := filepath.Join(dir, "d")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"status", "--porcelain", "--", ".", ":!ü"}, "A  \"d/new file\"\n"},
		{[]string{"status", "--porcelain", "--", ":(exclude)new file"}, " M hello.txt\n?? \"d/\\303\\274\"\n"},
		{[]string{"status"}, "On branch main\nChanges to be committed:\n  (use \"git restore --staged <file>...\" to unstage)\n\tnew file:   new file\n\nChanges not staged for commit:\n  (use \"git add <file>...\" to update what will be committed)\n  (use \"git restore <file>...\" to discard changes in working directory)\n\tmodified:   ../hello.txt\n\nUntracked files:\n  (use \"git add <file>...\" to include in what will be committed)\n\t\"\\303\\274\"\n\n"},
	} {
		got := round5Run(t, sub, tc.args...).Stdout
		if got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.args, got, tc.want)
		}
		if _, err := os.Stat("/usr/bin/git"); err == nil {
			want, stderr, code := hostGitCode(t, sub, tc.args...)
			if code != 0 || got != want {
				t.Errorf("host %v: got %q, want %q (%d %s)", tc.args, got, want, code, stderr)
			}
		}
	}
}

func TestRound5ReplayAndMerge(t *testing.T) {
	dir := round5Repo(t)
	round5Run(t, dir, "checkout", "-q", "-b", "side")
	round5File(t, dir, "incoming", "side\n")
	round5Run(t, dir, "add", "incoming")
	round5Run(t, dir, "commit", "-qm", "side")
	round5Run(t, dir, "checkout", "-q", "-b", "topic", "main")
	head := round5Run(t, dir, "rev-parse", "HEAD").Stdout
	sub := filepath.Join(dir, "d")
	pick := []string{"cherry-pick", "--no-commit", "side"}
	if got := round5Run(t, sub, pick...).Stdout; got != "" {
		t.Errorf("cherry-pick output %q", got)
	}
	if got := round5Run(t, dir, "status", "--porcelain").Stdout; got != "A  incoming\n" {
		t.Errorf("post-pick status %q", got)
	}
	if got := round5Run(t, dir, "rev-parse", "HEAD").Stdout; got != head {
		t.Errorf("cherry-pick moved HEAD to %q", got)
	}
	for name, want := range map[string]string{
		"MERGE_MSG":  "side\n",
		"AUTO_MERGE": round5Run(t, dir, "write-tree").Stdout,
	} {
		if data, err := os.ReadFile(filepath.Join(dir, ".git", name)); err != nil || string(data) != want {
			t.Fatalf("post-pick %s: %q %v, want %q", name, data, err, want)
		}
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		index := round5Run(t, dir, "ls-files", "-s").Stdout
		round5Run(t, dir, "reset", "-q", "--hard")
		out, stderr, code := hostGitCode(t, sub, pick...)
		staged, _, _ := hostGitCode(t, dir, "ls-files", "-s")
		if code != 0 || out != "" || staged != index {
			t.Fatalf("host pick: %d %q %q, index %q want %q", code, out, stderr, staged, index)
		}
	}
	round5Run(t, dir, "reset", "-q", "--hard")
	round5File(t, dir, "hello.txt", "topic\n")
	round5Run(t, dir, "commit", "-qam", "topic")
	merge := []string{"merge", "-q", "side"}
	round5Run(t, sub, merge...)
	if got := round5Run(t, dir, "show", "-s", "--format=%s").Stdout; got != "Merge branch 'side' into topic\n" {
		t.Errorf("merge subject %q", got)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		hash := round5Run(t, dir, "rev-parse", "HEAD").Stdout
		round5Run(t, dir, "reset", "-q", "--hard", "HEAD^")
		_, stderr, code := hostGitCode(t, sub, merge...)
		want, _, _ := hostGitCode(t, dir, "rev-parse", "HEAD")
		if code != 0 || hash != want {
			t.Fatalf("host merge: %d %s, hash %q want %q", code, stderr, hash, want)
		}
	}

	round5Run(t, dir, "checkout", "-q", "main")
	round5Run(t, dir, "merge", "--ff-only", "--no-autostash", "side")
	round5Run(t, dir, "update-index", "--chmod=+x", "incoming")
	round5Run(t, dir, "commit", "-qm", "chmod")
	if err := os.Chmod(filepath.Join(dir, "incoming"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := round5Run(t, dir, "ls-files", "-s").Stdout
	rev := []string{"revert", "--no-edit", "side"}
	if res, err := Exec(context.Background(), dir, rev); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("revert mode conflict: %+v, %v", res, err)
	}
	if after := round5Run(t, dir, "ls-files", "-s").Stdout; before != after {
		t.Fatal("refused revert changed index")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "incoming")); err != nil || string(data) != "side\n" {
		t.Fatalf("refused revert changed file: %q %v", data, err)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		if _, _, code := hostGitCode(t, dir, rev...); code != 1 {
			t.Fatalf("host revert conflict status %d", code)
		}
		got := round5Run(t, dir, "status").Stdout
		want, _, _ := hostGitCode(t, dir, "status")
		if got != want || !strings.Contains(got, "deleted by them: incoming") {
			t.Errorf("conflict status: got %q, want %q", got, want)
		}
	}
}

func TestRound5WorktreeInterop(t *testing.T) {
	dir := round5Repo(t)
	if _, err := ConfigSet(dir, "core.autocrlf", "true", false, false); err != nil {
		t.Fatal(err)
	}
	round5File(t, dir, "hello.txt", "main is dirty\n")
	sub := filepath.Join(dir, "d")
	target := filepath.Join(t.TempDir(), "linked")
	rel, err := filepath.Rel(sub, target)
	if err != nil {
		t.Fatal(err)
	}
	got := round5Run(t, sub, "worktree", "add", "-b", "topic", rel, "main")
	if !strings.HasSuffix(got.Stdout, " base\n") || !strings.HasPrefix(got.Stdout, "HEAD is now at ") ||
		got.Stderr != "Preparing worktree (new branch 'topic')\n" {
		t.Fatalf("worktree add output: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(target, "hello.txt")); err != nil || string(data) != "hello\r\n" {
		t.Fatalf("linked checkout: %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "hello.txt")); err != nil || string(data) != "main is dirty\n" {
		t.Fatalf("main checkout: %q, %v", data, err)
	}
	if got := round5Run(t, target, "status").Stdout; got != "On branch topic\nnothing to commit, working tree clean\n" {
		t.Fatalf("linked status %q", got)
	}
	force := []string{"branch", "-f", "topic", "HEAD"}
	res, err := Exec(context.Background(), dir, force)
	if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "used by worktree") {
		t.Fatalf("force update of checked out branch: %+v, %v", res, err)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		out, stderr, code := hostGitCode(t, target, "status", "--porcelain")
		if code != 0 || out != "" {
			t.Fatalf("host status of native worktree: %d %q %q", code, out, stderr)
		}
		_, _, code = hostGitCode(t, dir, force...)
		if code != res.ExitCode {
			t.Fatalf("host force update: %d, native %d", code, res.ExitCode)
		}
		other := filepath.Join(t.TempDir(), "host worktree")
		rel, err := filepath.Rel(sub, other)
		if err != nil {
			t.Fatal(err)
		}
		_, stderr, code = hostGitCode(t, sub, "worktree", "add", "-q", "-b", "host-topic", rel, "main")
		if code != 0 || stderr != "" {
			t.Fatalf("host worktree add: %d %s", code, stderr)
		}
		round5File(t, other, "hello.txt", "host worktree edited\r\n")
		round5Run(t, filepath.Join(other, "d"), "commit", "-qam", "host linked commit")
		want := round5Run(t, other, "rev-parse", "HEAD").Stdout
		if out, _, code := hostGitCode(t, dir, "rev-parse", "host-topic"); code != 0 || out != want {
			t.Fatalf("host sees linked commit: %d %q want %q", code, out, want)
		}
	}
}

func TestRound5StashRejectsDeletedIndexSelection(t *testing.T) {
	dir := round5Repo(t)
	round5Run(t, dir, "rm", "-q", "d/base")
	args := []string{"stash", "push", "-q", "--", "d"}
	res, err := Exec(context.Background(), dir, args)
	if err != nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "did not match") {
		t.Fatalf("stash: %+v, %v", res, err)
	}
	if got := round5Run(t, dir, "status", "--porcelain").Stdout; got != "D  d/base\n" {
		t.Fatalf("stash changed state: %q", got)
	}
	if got := round5Run(t, dir, "stash", "list").Stdout; got != "" {
		t.Fatalf("stash was saved: %q", got)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		_, stderr, code := hostGitCode(t, dir, args...)
		if code != res.ExitCode || !strings.Contains(stderr, "did not match") {
			t.Fatalf("host stash: %d %q", code, stderr)
		}
	}
}
