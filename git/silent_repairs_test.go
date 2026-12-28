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

func TestSilentConformanceRepairs(t *testing.T) {
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	t.Run("reset_unborn_HEAD", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "a", "hello\n")
		if res, err := Exec(context.Background(), dir, []string{"add", "a"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("add: %+v %v", res, err)
		}
		res, err := Exec(context.Background(), dir, []string{"reset", "HEAD"})
		if err != nil || res.ExitCode == 0 {
			t.Fatalf("git reset HEAD on unborn branch succeeded: res=%+v err=%v", res, err)
		}
		// Bare `git reset` without explicit HEAD must still unstage on an unborn branch.
		res, err = Exec(context.Background(), dir, []string{"reset"})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("bare git reset on unborn branch failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("checkout_ambiguous", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, dir, map[string]string{"world": "v1\n", "all": "v1\n"}, "c1")
		if res, err := Exec(context.Background(), dir, []string{"branch", "world"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("branch: %+v %v", res, err)
		}
		res, err := Exec(context.Background(), dir, []string{"checkout", "world", "all"})
		if err != nil || res.ExitCode == 0 {
			t.Fatalf("ambiguous checkout world all succeeded: res=%+v err=%v", res, err)
		}
		sub := filepath.Join(dir, "sub")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		// sub/world does not exist -> not ambiguous.
		res, err = Exec(context.Background(), sub, []string{"checkout", "world", "../all"})
		if err != nil || res.ExitCode != 0 {
			t.Fatalf("non-ambiguous subdir checkout failed: res=%+v err=%v", res, err)
		}
		write(t, sub, "world", "collision\n")
		res, err = Exec(context.Background(), sub, []string{"checkout", "world", "../all"})
		if err != nil || res.ExitCode == 0 {
			t.Fatalf("ambiguous subdir checkout succeeded: res=%+v err=%v", res, err)
		}
	})

	t.Run("rev_parse_ambiguous_worktree_refs", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, dir, map[string]string{"f": "1\n"}, "c1")
		wt1 := filepath.Join(t.TempDir(), "wt1")
		if res, err := Exec(context.Background(), dir, []string{"worktree", "add", wt1}); err != nil || res.ExitCode != 0 {
			t.Fatalf("worktree add: %+v %v", res, err)
		}
		headRes, err := Exec(context.Background(), dir, []string{"rev-parse", "HEAD"})
		if err != nil || headRes.ExitCode != 0 {
			t.Fatalf("rev-parse HEAD: %+v %v", headRes, err)
		}
		headOID := strings.TrimSpace(headRes.Stdout)

		for _, refShort := range []string{"main-worktree/HEAD", "worktrees/wt1/HEAD"} {
			if res, err := Exec(context.Background(), dir, []string{"update-ref", "refs/heads/" + refShort, headOID}); err != nil || res.ExitCode != 0 {
				t.Fatalf("update-ref %s: %+v %v", refShort, res, err)
			}
			res, err := Exec(context.Background(), dir, []string{"rev-parse", refShort})
			if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != headOID {
				t.Fatalf("rev-parse %s: res=%+v err=%v", refShort, res, err)
			}
			if !strings.Contains(res.Stderr, refShort) || !strings.Contains(res.Stderr, "ambiguous") {
				t.Fatalf("rev-parse %s missing ambiguity warning on stderr: %q", refShort, res.Stderr)
			}
		}
	})

	t.Run("submodule_status_and_ignore", func(t *testing.T) {
		top := t.TempDir()
		sub := filepath.Join(top, "sub")
		if _, err := Init(InitOptions{Path: top, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		if _, err := Init(InitOptions{Path: sub, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, sub, map[string]string{"foo": "initial\n"}, "sub init")
		cmd := exec.Command("/usr/bin/git", "add", "sub")
		cmd.Dir = top
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git add sub: %v: %s", err, out)
		}
		cmd = exec.Command("/usr/bin/git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "add sub")
		cmd.Dir = top
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git commit sub: %v: %s", err, out)
		}

		// Clean submodule -> nothing to commit.
		res, err := Exec(context.Background(), top, []string{"status"})
		if err != nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "nothing to commit") {
			t.Fatalf("clean submodule status: res=%+v err=%v", res, err)
		}

		// Modified file in submodule -> " m sub" and "(modified content)" without "(new commits)".
		write(t, sub, "foo", "changed\n")
		res, err = Exec(context.Background(), top, []string{"status", "--short"})
		if err != nil || res.Stdout != " m sub\n" {
			t.Fatalf("modified submodule short status: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), top, []string{"status"})
		if err != nil || !strings.Contains(res.Stdout, "modified:   sub (modified content)") {
			t.Fatalf("modified submodule long status: got %q err=%v", res.Stdout, err)
		}

		// Reset modified file, add untracked file in submodule -> " ? sub", hidden by -uno and diff.ignoreSubmodules=dirty.
		if _, err := Exec(context.Background(), sub, []string{"checkout", "--", "foo"}); err != nil {
			t.Fatal(err)
		}
		write(t, sub, "untracked", "u\n")
		res, err = Exec(context.Background(), top, []string{"status", "--short"})
		if err != nil || res.Stdout != " ? sub\n" {
			t.Fatalf("untracked submodule short status: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), top, []string{"status", "-uno"})
		if err != nil || !strings.Contains(res.Stdout, "nothing to commit") {
			t.Fatalf("status -uno with untracked in submodule: got %q err=%v", res.Stdout, err)
		}
		if _, err := ConfigSet(top, "diff.ignoreSubmodules", "dirty", false, false); err != nil {
			t.Fatal(err)
		}
		res, err = Exec(context.Background(), top, []string{"checkout", "HEAD"})
		if err != nil || res.ExitCode != 0 || res.Stdout != "" {
			t.Fatalf("checkout HEAD with diff.ignoreSubmodules=dirty: res=%+v err=%v", res, err)
		}
		_, _ = ConfigSet(top, "diff.ignoreSubmodules", "", false, true)

		// Empty submodule directory -> clean ("nothing to commit").
		if err := os.RemoveAll(sub); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		res, err = Exec(context.Background(), top, []string{"status"})
		if err != nil || !strings.Contains(res.Stdout, "nothing to commit") {
			t.Fatalf("empty submodule dir status: got %q err=%v", res.Stdout, err)
		}
	})

	t.Run("push_errors_and_matching_refusal", func(t *testing.T) {
		bare := t.TempDir()
		if _, err := Init(InitOptions{Path: bare, Bare: true}); err != nil {
			t.Fatal(err)
		}
		work := t.TempDir()
		if _, err := Init(InitOptions{Path: work, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, work, map[string]string{"a": "1\n"}, "c1")
		if _, err := Exec(context.Background(), work, []string{"remote", "add", "origin", bare}); err != nil {
			t.Fatal(err)
		}

		// Empty remote "" must fail 128.
		res, err := Exec(context.Background(), work, []string{"push", "", "main"})
		if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "bad repository ''") {
			t.Fatalf("push empty remote: res=%+v err=%v", res, err)
		}

		// Ambiguous branch + tag foo must fail before pushing.
		_, _ = Exec(context.Background(), work, []string{"branch", "foo"})
		_, _ = Exec(context.Background(), work, []string{"tag", "foo"})
		res, err = Exec(context.Background(), work, []string{"push", "origin", "foo"})
		if err != nil || res.ExitCode == 0 || !strings.Contains(res.Stderr, "matches more than one") {
			t.Fatalf("push ambiguous foo: res=%+v err=%v", res, err)
		}

		// push with no refspec and push.default=matching must decline with ErrUnsupported.
		if _, err := ConfigSet(work, "push.default", "matching", false, false); err != nil {
			t.Fatal(err)
		}
		_, err = Exec(context.Background(), work, []string{"push"})
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("push with push.default=matching: got err=%v, want ErrUnsupported", err)
		}
	})

	t.Run("intent_to_add_status_and_diff", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, dir, map[string]string{"1.t": "1\n"}, "c1")
		_, _ = Exec(context.Background(), dir, []string{"rm", "1.t"})
		write(t, dir, "1.t", "1\n")
		write(t, dir, "file", "new\n")
		if res, err := Exec(context.Background(), dir, []string{"add", "-N", "1.t", "file"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("add -N: %+v %v", res, err)
		}
		res, err := Exec(context.Background(), dir, []string{"status", "--porcelain"})
		if err != nil || res.Stdout != "DA 1.t\n A file\n" {
			t.Fatalf("porcelain ita: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), dir, []string{"status", "--porcelain=v2"})
		if err != nil || !strings.Contains(res.Stdout, "1 DA N... 100644 000000 100644 ") || !strings.Contains(res.Stdout, " 0000000000000000000000000000000000000000 1.t\n") {
			t.Fatalf("porcelain=v2 ita: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), dir, []string{"diff", "--", "file"})
		if err != nil || !strings.Contains(res.Stdout, "new file mode 100644\nindex 0000000..") {
			t.Fatalf("diff ita: got %q err=%v", res.Stdout, err)
		}
	})

	t.Run("misc_everyday_silent_cases", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "binbin"), []byte("a\x00b\x00c\x00\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		write(t, dir, ".gitignore", "tracked/\n")
		_, _ = Exec(context.Background(), dir, []string{"add", "binbin", ".gitignore"})
		_, _ = Exec(context.Background(), dir, []string{"commit", "-m", "subject\n\n\ttab indent"})

		// Binary chmod --stat prints "Bin" without "7 -> 7 bytes".
		if err := os.Chmod(filepath.Join(dir, "binbin"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, _ = Exec(context.Background(), dir, []string{"update-index", "--add", "--chmod=+x", "binbin"})
		res, err := Exec(context.Background(), dir, []string{"diff", "HEAD", "--stat"})
		if err != nil || !strings.Contains(res.Stdout, "binbin | Bin\n") {
			t.Fatalf("binary chmod --stat: got %q err=%v", res.Stdout, err)
		}

		// Tab expansion in git show -s.
		res, err = Exec(context.Background(), dir, []string{"show", "-s"})
		if err != nil || !strings.Contains(res.Stdout, "\n            tab indent\n") {
			t.Fatalf("show -s default tabexpand: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), dir, []string{"show", "-s", "--expand-tabs=4"})
		if err != nil || !strings.Contains(res.Stdout, "\n        tab indent\n") {
			t.Fatalf("show -s --expand-tabs=4: got %q err=%v", res.Stdout, err)
		}
		res, err = Exec(context.Background(), dir, []string{"show", "-s", "--no-expand-tabs"})
		if err != nil || !strings.Contains(res.Stdout, "\n    \ttab indent\n") {
			t.Fatalf("show -s --no-expand-tabs: got %q err=%v", res.Stdout, err)
		}

		// Ignored nested git repo under --porcelain --ignored -u.
		nested := filepath.Join(dir, "tracked", "submodule")
		if _, err := Init(InitOptions{Path: nested, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, nested, map[string]string{"i.t": "i\n"}, "init")
		res, err = Exec(context.Background(), dir, []string{"status", "--porcelain", "--ignored", "-u", "tracked/submodule"})
		if err != nil || res.Stdout != "!! tracked/submodule/\n" {
			t.Fatalf("ignored nested repo status: got %q err=%v", res.Stdout, err)
		}

		// nativeClone prints "Cloning into 'dst'...\n" on stderr.
		cloneParent := t.TempDir()
		res, err = Exec(context.Background(), cloneParent, []string{"clone", "-n", dir, "dst"})
		if err != nil || res.ExitCode != 0 || res.Stdout != "" || res.Stderr != "Cloning into 'dst'...\n" {
			t.Fatalf("nativeClone output: res=%+v err=%v", res, err)
		}

		// GIT_EXTERNAL_DIFF and GIT_TRACE_PACKET decline with ErrUnsupported.
		t.Setenv("GIT_EXTERNAL_DIFF", "echo")
		if _, err := Exec(context.Background(), dir, []string{"diff"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("GIT_EXTERNAL_DIFF diff: got %v, want ErrUnsupported", err)
		}
		t.Setenv("GIT_EXTERNAL_DIFF", "")
		t.Setenv("GIT_TRACE_PACKET", filepath.Join(t.TempDir(), "trace"))
		if _, err := Exec(context.Background(), cloneParent, []string{"-C", "dst", "fetch"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("GIT_TRACE_PACKET fetch: got %v, want ErrUnsupported", err)
		}
	})
}
