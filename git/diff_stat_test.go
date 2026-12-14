package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestNativeDiffStat pins `git diff --stat [-- PATH...]` (and the --cached
// form) against host git: each changed file renders as " file | N +-"
// with a summary line, byte-identical when host git is present.
func TestNativeDiffStat(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no host git on PATH")
	}
	ctx := context.Background()

	t.Run("worktree", func(t *testing.T) {
		dir := makeTwoCommitRepo(t)
		setLocalIdentity(t, dir)
		// a.txt is "line1\nline2\n"; add a line and edit b.txt (tracked c?).
		// makeTwoCommitRepo tracks only a.txt, so add a second tracked file.
		if _, err := Exec(ctx, dir, []string{"add", "a.txt"}); err != nil {
			t.Fatalf("add: %v", err)
		}
		// Introduce a second tracked file via host git layout used by parity:
		// use pRepo-like contents? Reuse dirtyFile on a.txt and a new staged file.
		dirtyFile(t, dir, "a.txt", "line1\nline2\nline3\n")
		if _, err := Exec(ctx, dir, []string{"diff", "--stat"}); err != nil {
			t.Fatalf("diff --stat: %v", err)
		}
		res, err := Exec(ctx, dir, []string{"diff", "--stat"})
		if err != nil {
			t.Fatalf("diff --stat: %v", err)
		}
		host := hostGit(t, dir, "diff", "--stat")
		if res.Stdout != host {
			t.Errorf("diff --stat mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
		if !strings.Contains(res.Stdout, " a.txt | 1 +") {
			t.Errorf("stat = %q, want ` a.txt | 1 +` line per git's ` file | N +-` format", res.Stdout)
		}
		if !strings.Contains(res.Stdout, "1 file changed, 1 insertion(+)") {
			t.Errorf("stat = %q, want summary line", res.Stdout)
		}
		// Path-filtered form.
		res, err = Exec(ctx, dir, []string{"diff", "--stat", "--", "a.txt"})
		if err != nil {
			t.Fatalf("diff --stat -- a.txt: %v", err)
		}
		host = hostGit(t, dir, "diff", "--stat", "--", "a.txt")
		if res.Stdout != host {
			t.Errorf("diff --stat -- a.txt mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
		res, err = Exec(ctx, dir, []string{"diff", "--stat", "a.txt"})
		if err != nil {
			t.Fatalf("diff --stat a.txt: %v", err)
		}
		host = hostGit(t, dir, "diff", "--stat", "a.txt")
		if res.Stdout != host {
			t.Errorf("diff --stat a.txt mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
	})

	t.Run("cached", func(t *testing.T) {
		dir := makeTwoCommitRepo(t)
		setLocalIdentity(t, dir)
		dirtyFile(t, dir, "a.txt", "line1\nline2\nline3\n")
		if _, err := Exec(ctx, dir, []string{"add", "a.txt"}); err != nil {
			t.Fatalf("add: %v", err)
		}
		res, err := Exec(ctx, dir, []string{"diff", "--cached", "--stat"})
		if err != nil {
			t.Fatalf("diff --cached --stat: %v", err)
		}
		host := hostGit(t, dir, "diff", "--cached", "--stat")
		if res.Stdout != host {
			t.Errorf("diff --cached --stat mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
		if !strings.Contains(res.Stdout, " a.txt | 1 +") {
			t.Errorf("cached stat = %q, want ` a.txt | 1 +` line", res.Stdout)
		}
		// Path after --.
		res, err = Exec(ctx, dir, []string{"diff", "--cached", "--stat", "--", "a.txt"})
		if err != nil {
			t.Fatalf("diff --cached --stat -- a.txt: %v", err)
		}
		host = hostGit(t, dir, "diff", "--cached", "--stat", "--", "a.txt")
		if res.Stdout != host {
			t.Errorf("diff --cached --stat -- a.txt mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
	})

	t.Run("multi-file and delete", func(t *testing.T) {
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "a.txt", "a\n")
		write(t, dir, "b.txt", "b\n")
		write(t, dir, "dir/c.txt", "c\n")
		hostGit(t, dir, "add", "-A")
		hostGit(t, dir, "commit", "-q", "-m", "init")
		write(t, dir, "a.txt", "a2\n")
		write(t, dir, "b.txt", "b\nnew\n")
		if err := os.Remove(filepath.Join(dir, "dir", "c.txt")); err != nil {
			t.Fatal(err)
		}
		res, err := Exec(ctx, dir, []string{"diff", "--stat"})
		if err != nil {
			t.Fatalf("diff --stat (multi): %v", err)
		}
		host := hostGit(t, dir, "diff", "--stat")
		if res.Stdout != host {
			t.Errorf("diff --stat (multi) mismatch\nnative:\n%s\nhost:\n%s", res.Stdout, host)
		}
		// Per-file ` | N +-` lines (padding varies with the widest name).
		if !strings.Contains(res.Stdout, "a.txt") || !strings.Contains(res.Stdout, "2 +-") || !strings.Contains(res.Stdout, "1 +") {
			t.Errorf("multi stat = %q, want per-file ` | N +-` lines", res.Stdout)
		}
		if !strings.Contains(res.Stdout, "3 files changed") {
			t.Errorf("multi stat = %q, want 3-files summary", res.Stdout)
		}
	})

	t.Run("clean is empty", func(t *testing.T) {
		dir := makeTwoCommitRepo(t)
		res, err := Exec(ctx, dir, []string{"diff", "--stat"})
		if err != nil {
			t.Fatalf("diff --stat (clean): %v", err)
		}
		if res.Stdout != "" {
			t.Errorf("clean = %q, want empty", res.Stdout)
		}
		host := hostGit(t, dir, "diff", "--stat")
		if res.Stdout != host {
			t.Errorf("clean native %q != host %q", res.Stdout, host)
		}
		res, err = Exec(ctx, dir, []string{"diff", "--cached", "--stat"})
		if err != nil {
			t.Fatalf("diff --cached --stat (clean): %v", err)
		}
		if res.Stdout != "" {
			t.Errorf("cached clean = %q, want empty", res.Stdout)
		}
	})
}

// The fixture's worktree, index and two commits all have different contents.
func TestNativeDiffStatRevisions(t *testing.T) {
	const between = " a.txt | 1 +\n 1 file changed, 1 insertion(+)\n"
	const worktree = " a.txt  | 2 +-\n staged | 2 ++\n 2 files changed, 3 insertions(+), 1 deletion(-)\n"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"flag before revisions", []string{"--stat", "HEAD^", "HEAD"}, between},
		{"flag after revisions", []string{"HEAD^", "HEAD", "--stat"}, between},
		{"one revision versus worktree", []string{"HEAD^", "--stat"}, worktree},
		{"two dot range", []string{"--stat", "HEAD^..HEAD"}, between},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := makeTwoCommitRepo(t)
			write(t, dir, "staged", "first\n")
			if _, err := Add(AddOptions{RepoPath: dir, All: true}); err != nil {
				t.Fatal(err)
			}
			write(t, dir, "staged", "first\nsecond\n")
			write(t, dir, "a.txt", "replacement\n")
			write(t, dir, "untracked", "omit\n")
			res, err := ExecOrExternal(context.Background(), dir, append([]string{"diff"}, tc.args...), false)
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != 0 || res.Stderr != "" || res.Stdout != tc.want {
				t.Fatalf("diff %v = %+v, want stdout %q", tc.args, res, tc.want)
			}
		})
	}
}

func TestNativeStatusShortBranch(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	write(t, dir, "a.txt", "dirty\n")
	want := "## " + currentBranch(t, dir) + "\n M a.txt\n"
	res, err := ExecOrExternal(context.Background(), dir, []string{"status", "-sb"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 || res.Stderr != "" || res.Stdout != want {
		t.Fatalf("status -sb = %+v, want stdout %q", res, want)
	}
}

func TestNativeDiffStatScaledGraph(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	commitFiles(t, dir, map[string]string{
		"a.txt": "line1\nreplaced\n",
		"b.txt": strings.Repeat("new\n", 200),
	}, "long graph")
	want := " a.txt |   2 +-\n b.txt | 200 " + strings.Repeat("+", 66) +
		"\n 2 files changed, 201 insertions(+), 1 deletion(-)\n"
	res, err := Exec(context.Background(), dir, []string{"diff", "HEAD^..HEAD", "--stat"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Stdout != want {
		t.Fatalf("scaled stat = %q, want %q", res.Stdout, want)
	}
}
