package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mergeWaiting returns a repository where host git stopped before the merge
// commit. conflict leaves a.txt unmerged.
func mergeWaiting(t *testing.T, conflict bool) string {
	t.Helper()
	identityEnv(t, map[string]string{"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e", "GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e"})
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hostGit(t, dir, "init", "-q", "-b", "main")
	write("a.txt", "base\n")
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "base")
	hostGit(t, dir, "checkout", "-qb", "side")
	write("side.txt", "side\n")
	if conflict {
		write("a.txt", "side\n")
	}
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "side")
	hostGit(t, dir, "checkout", "-q", "main")
	write("main.txt", "main\n")
	if conflict {
		write("a.txt", "main\n")
	}
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "main")
	_, err := plainGit(t, dir, "merge", "-q", "--no-commit", "--no-ff", "side")
	if (err != nil) != conflict {
		t.Fatalf("host merge: %v", err)
	}
	return dir
}

func parents(t *testing.T, dir string) int {
	t.Helper()
	return len(strings.Fields(hostGit(t, dir, "log", "-1", "--format=%P")))
}

// The commit that ends a merge has both sides as parents, and git no longer
// sees a merge under way.
func TestCommitConcludesMerge(t *testing.T) {
	for name, commit := range map[string]func(string) error{
		"argv": func(dir string) error {
			engine(t, dir, "commit", "-q", "-m", "merged")
			return nil
		},
		"typed": func(dir string) error {
			_, err := Commit(CommitOptions{RepoPath: dir, Message: "merged"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := mergeWaiting(t, false)
			if err := commit(dir); err != nil {
				t.Fatal(err)
			}
			if n := parents(t, dir); n != 2 {
				t.Errorf("parents = %d, want 2", n)
			}
			if _, err := os.Stat(filepath.Join(dir, ".git", "MERGE_HEAD")); !os.IsNotExist(err) {
				t.Errorf("MERGE_HEAD is still there: %v", err)
			}
			if out := hostGit(t, dir, "status", "--porcelain"); out != "" {
				t.Errorf("status: %q", out)
			}
		})
	}
}

// Forms git refuses during a merge change nothing.
func TestCommitRefusedDuringMerge(t *testing.T) {
	for name, tc := range map[string]struct {
		conflict bool
		args     []string
	}{
		"amend":    {false, []string{"commit", "--amend", "-m", "x"}},
		"paths":    {false, []string{"commit", "-m", "x", "--", "side.txt"}},
		"unmerged": {true, []string{"commit", "-m", "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := mergeWaiting(t, tc.conflict)
			state := func() string {
				return hostGit(t, dir, "rev-parse", "HEAD", "MERGE_HEAD") + hostGit(t, dir, "ls-files", "-s")
			}
			before := state()
			res, err := Exec(context.Background(), dir, tc.args)
			if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "fatal: ") {
				t.Fatalf("%v: %v %+v, want exit 128", tc.args, err, res)
			}
			if after := state(); after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
			if _, err := plainGit(t, dir, tc.args...); err == nil {
				t.Error("host git accepts this form")
			}
		})
	}
}

func TestCommitWithAuthorWinsOverEnvironment(t *testing.T) {
	dir := mergeWaiting(t, false)
	res, err := Exec(WithAuthor(context.Background(), "Flag", ""), dir, []string{"commit", "-q", "-m", "m"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%v %+v", err, res)
	}
	if got := who(t, dir); !strings.HasPrefix(got, "Flag <a@e>") || !strings.Contains(got, "| C <c@e>") {
		t.Errorf("identity %q", got)
	}
}

// Every way to resolve a conflict that git takes leads to the merge commit.
func TestCommitAfterResolvingConflict(t *testing.T) {
	for name, steps := range map[string][][]string{
		"add":         {{"add", "a.txt"}, {"commit", "-q", "-m", "m"}},
		"add deleted": {{"add", "a.txt"}, {"commit", "-q", "-m", "m"}},
		"add dot":     {{"add", "."}, {"commit", "-q", "-m", "m"}},
		"add all":     {{"add", "-A"}, {"commit", "-q", "-m", "m"}},
		"add update":  {{"add", "-u"}, {"commit", "-q", "-m", "m"}},
		"commit all":  {{"commit", "-q", "-a", "-m", "m"}},
		"ours":        {{"checkout", "--ours", "--", "a.txt"}, {"add", "a.txt"}, {"commit", "-q", "-m", "m"}},
		"theirs":      {{"checkout", "--theirs", "--", "a.txt"}, {"add", "a.txt"}, {"commit", "-q", "-m", "m"}},
		"rm":          {{"rm", "-q", "a.txt"}, {"commit", "-q", "-m", "m"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir, twin := mergeWaiting(t, true), mergeWaiting(t, true)
			for _, d := range []string{dir, twin} {
				if name == "add deleted" {
					if err := os.Remove(filepath.Join(d, "a.txt")); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("both\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for _, args := range steps {
				res, err := Exec(context.Background(), dir, args)
				if errors.Is(err, ErrUnsupported) { // the caller runs host git
					hostGit(t, dir, args...)
				} else if err != nil || res.ExitCode != 0 {
					t.Fatalf("%v: %v %+v", args, err, res)
				}
				hostGit(t, twin, args...)
			}
			if n := parents(t, dir); n != 2 {
				t.Errorf("parents = %d, want 2", n)
			}
			for _, args := range [][]string{{"ls-files", "-s"}, {"ls-tree", "-r", "HEAD"}, {"status", "--porcelain"}} {
				if got, want := hostGit(t, dir, args...), hostGit(t, twin, args...); got != want {
					t.Errorf("%v:\n%s\nwant\n%s", args, got, want)
				}
			}
		})
	}
}

func TestCommitAllMergeSummary(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	main := currentBranch(t, dir)
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@example.invalid",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@example.invalid",
		"GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
	})
	mustExec(t, dir, "checkout", "-q", "-b", "side", "HEAD~1")
	commitFiles(t, dir, map[string]string{"side.txt": "side\n"}, "side")
	mustExec(t, dir, "checkout", "-q", main)
	second := checkoutRev(t, dir, "HEAD")
	mergeHead := filepath.Join(dir, ".git", "MERGE_HEAD")
	side := checkoutRev(t, dir, "side")
	if err := os.WriteFile(mergeHead, []byte(side+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "a.txt", "committing edits during merge\n")
	args := []string{"commit", "-am", "merged"}
	want := ""
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		var err error
		want, err = plainGit(t, dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, dir, "reset", "-q", "--soft", second)
		if err := os.WriteFile(mergeHead, []byte(side+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got := mustExec(t, dir, args...).Stdout
	head := checkoutRev(t, dir, "HEAD")
	if fixed := "[" + main + " " + head[:7] + "] merged\n Author: A <a@example.invalid>\n"; got != fixed {
		t.Fatalf("summary = %q, want %q", got, fixed)
	}
	if want != "" && got != want {
		t.Fatalf("summary = %q, host = %q", got, want)
	}
}
