package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func realGitBin(t *testing.T) string {
	t.Helper()
	if _, err := os.Stat("/usr/bin/git"); runtime.GOOS != "windows" && err == nil {
		return "/usr/bin/git"
	}
	p, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no host git")
	}
	return p
}

func runRealGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(realGitBin(t), args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustRealGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runRealGit(t, dir, args...)
	if err != nil {
		t.Fatalf("real git %v: %v\n%s", args, err, out)
	}
	return out
}

// 1. Aborting an in-progress merge with native `git reset --hard HEAD` (or
// typed Reset / `checkout -f`) leaves MERGE_HEAD behind; the next unrelated
// `git commit` silently records a 2-parent merge commit claiming `side` was
// merged even though `side`'s files were discarded.
func TestMergeStateAbortedMergeViaResetWritesBogusSecondParent(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "base.txt", "base\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		write(t, dir, "side.txt", "side\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		write(t, dir, "main.txt", "main\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "main")
		mustRealGit(t, dir, "merge", "-q", "--no-commit", "--no-ff", "side")
		return dir
	}
	dir, twin := setup(), setup()

	engine(t, dir, "reset", "--hard", "HEAD")
	mustRealGit(t, twin, "reset", "--hard", "HEAD")

	for _, d := range []string{dir, twin} {
		write(t, d, "unrelated.txt", "ok\n")
	}
	engine(t, dir, "add", "unrelated.txt")
	engine(t, dir, "commit", "-q", "-m", "unrelated")
	mustRealGit(t, twin, "add", "unrelated.txt")
	mustRealGit(t, twin, "commit", "-q", "-m", "unrelated")

	gotParents := len(strings.Fields(mustRealGit(t, dir, "log", "-1", "--format=%P")))
	wantParents := len(strings.Fields(mustRealGit(t, twin, "log", "-1", "--format=%P")))
	if gotParents != wantParents {
		t.Fatalf("parents after aborted merge = %d, want %d (twin); side.txt in HEAD tree: %q",
			gotParents, wantParents, mustRealGit(t, dir, "ls-tree", "-r", "--name-only", "HEAD"))
	}
}

// 2. Running `git add .` from a subdirectory during a merge collapses and
// stages unmerged paths outside that subdirectory, letting `git commit` record
// unresolved conflict markers instead of refusing.
func TestMergeStateAddDotInSubdirResolvesUnmergedSibling(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "sub/a.txt", "base\n")
		write(t, dir, "other/b.txt", "base\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		write(t, dir, "sub/a.txt", "side\n")
		write(t, dir, "other/b.txt", "side\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		write(t, dir, "sub/a.txt", "main\n")
		write(t, dir, "other/b.txt", "main\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "main")
		if _, err := runRealGit(t, dir, "merge", "-q", "--no-commit", "side"); err == nil {
			t.Fatal("expected conflict")
		}
		write(t, dir, "sub/a.txt", "resolved\n")
		return dir
	}
	dir, twin := setup(), setup()

	engine(t, filepath.Join(dir, "sub"), "add", ".")
	mustRealGit(t, filepath.Join(twin, "sub"), "add", ".")

	if _, err := runRealGit(t, twin, "commit", "-q", "-m", "premature"); err == nil {
		t.Fatal("real git unexpectedly accepted unmerged other/b.txt")
	}
	res, err := Exec(context.Background(), dir, []string{"commit", "-q", "-m", "premature"})
	if err == nil && res.ExitCode == 0 {
		t.Fatalf("native commit succeeded with unmerged other/b.txt containing:\n%s",
			mustRealGit(t, dir, "show", "HEAD:other/b.txt"))
	}
}

// 3. Removing a conflicted file together with its parent directory (`rm -rf sub`)
// and running `git add sub` mutates `.git/index` in collapseUnmerged and then
// fails in wt.Add("sub") (`entry not found` / ErrUnsupported).
func TestMergeStateAddRemovedConflictedDirFailsAfterMutatingIndex(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "keep.txt", "keep\n")
		write(t, dir, "sub/a.txt", "base\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		write(t, dir, "sub/a.txt", "side\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		write(t, dir, "sub/a.txt", "main\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "main")
		if _, err := runRealGit(t, dir, "merge", "-q", "--no-commit", "side"); err == nil {
			t.Fatal("expected conflict")
		}
		if err := os.RemoveAll(filepath.Join(dir, "sub")); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir, twin := setup(), setup()

	mustRealGit(t, twin, "add", "sub")
	mustRealGit(t, twin, "commit", "-q", "-m", "merged")

	res, err := Exec(context.Background(), dir, []string{"add", "sub"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec(add sub) = %v %+v (index now: %q); real git succeeded",
			err, res, mustRealGit(t, dir, "ls-files", "-s"))
	}
}

// 4. A failed `commit -a` (e.g. bad GIT_COMMITTER_DATE or missing message in
// typed Commit) writes collapsed stage-0 entries (pointing at OurMode) to
// `.git/index` before failing; a subsequent plain `git commit` then succeeds
// without conflict resolution and silently drops `side`'s changes to a.txt.
func TestMergeStateFailedCommitAllWipesConflictStagesAndLosesMergedContent(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	dir, twin := mergeWaiting(t, true), mergeWaiting(t, true)

	t.Setenv("GIT_COMMITTER_DATE", "not-a-valid-date")
	if _, err := runRealGit(t, twin, "commit", "-a", "-m", "m"); err == nil {
		t.Fatal("real git accepted invalid date")
	}
	res, err := Exec(context.Background(), dir, []string{"commit", "-a", "-m", "m"})
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("expected exit 128 on bad date, got %v %+v", err, res)
	}
	os.Unsetenv("GIT_COMMITTER_DATE")

	// Plain `git commit` (no -a, no add) must still be refused because a.txt was never resolved.
	if _, err := runRealGit(t, twin, "commit", "-q", "-m", "m"); err == nil {
		t.Fatal("real git accepted unmerged index")
	}
	res, err = Exec(context.Background(), dir, []string{"commit", "-q", "-m", "m"})
	if err == nil && res.ExitCode == 0 {
		t.Fatalf("plain commit succeeded after failed commit -a; committed HEAD:a.txt = %q while disk still had conflict markers",
			mustRealGit(t, dir, "show", "HEAD:a.txt"))
	}
}

// 5. `git add <submodule>` returns from stageGitlinks before collapseUnmerged
// runs, leaving all three conflict stages in `.git/index` so `git commit`
// refuses the resolved submodule.
func TestMergeStateAddConflictedSubmoduleLeavesUnmergedStages(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	subsrc := t.TempDir()
	mustRealGit(t, subsrc, "init", "-q", "-b", "main")
	write(t, subsrc, "f", "1\n")
	mustRealGit(t, subsrc, "add", ".")
	mustRealGit(t, subsrc, "commit", "-qm", "1")
	c1 := strings.TrimSpace(mustRealGit(t, subsrc, "rev-parse", "HEAD"))
	mustRealGit(t, subsrc, "checkout", "-qb", "b2", c1)
	write(t, subsrc, "f", "2\n")
	mustRealGit(t, subsrc, "add", ".")
	mustRealGit(t, subsrc, "commit", "-qm", "2")
	c2 := strings.TrimSpace(mustRealGit(t, subsrc, "rev-parse", "HEAD"))
	mustRealGit(t, subsrc, "checkout", "-qb", "b3", c1)
	write(t, subsrc, "f", "3\n")
	mustRealGit(t, subsrc, "add", ".")
	mustRealGit(t, subsrc, "commit", "-qm", "3")
	c3 := strings.TrimSpace(mustRealGit(t, subsrc, "rev-parse", "HEAD"))

	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		mustRealGit(t, dir, "-c", "protocol.file.allow=always", "submodule", "add", "-q", subsrc, "sub")
		mustRealGit(t, filepath.Join(dir, "sub"), "checkout", "-q", c1)
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		mustRealGit(t, filepath.Join(dir, "sub"), "checkout", "-q", c2)
		mustRealGit(t, dir, "add", "sub")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		mustRealGit(t, filepath.Join(dir, "sub"), "checkout", "-q", c3)
		mustRealGit(t, dir, "add", "sub")
		mustRealGit(t, dir, "commit", "-qm", "main")
		if _, err := runRealGit(t, dir, "merge", "-q", "--no-commit", "side"); err == nil {
			t.Fatal("expected submodule conflict")
		}
		return dir
	}
	dir, twin := setup(), setup()

	mustRealGit(t, twin, "add", "sub")
	mustRealGit(t, twin, "commit", "-q", "-m", "merged")

	engine(t, dir, "add", "sub")
	res, err := Exec(context.Background(), dir, []string{"commit", "-q", "-m", "merged"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("commit after add sub failed: %v %+v\nindex:\n%s",
			err, res, mustRealGit(t, dir, "ls-files", "-s"))
	}
}

// 6. After `git merge --squash` (no MERGE_HEAD), `git commit` leaves
// `.git/SQUASH_MSG` behind instead of removing it as real git does.
func TestMergeStateSquashMergeCommitLeavesStaleSquashMsg(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "a.txt", "base\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		write(t, dir, "side.txt", "side\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		mustRealGit(t, dir, "merge", "-q", "--squash", "side")
		return dir
	}
	dir, twin := setup(), setup()

	engine(t, dir, "commit", "-q", "-m", "squashed")
	mustRealGit(t, twin, "commit", "-q", "-m", "squashed")

	if _, err := os.Stat(filepath.Join(twin, ".git", "SQUASH_MSG")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("twin SQUASH_MSG unexpectedly present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "SQUASH_MSG")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("SQUASH_MSG still present after squash commit")
	}
}

// 7. Before the fix, during a conflicted `git merge --squash` (no MERGE_HEAD), `git commit -m x -- a.txt`
// bypasses prepareMergeCommit's unmerged check and runs commitOnlyPaths without
// collapseUnmerged, leaving stages 1/2/3 unmerged in `.git/index` after the commit.
func TestMergeStateConflictedSquashPartialCommitLeavesUnmergedIndex(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "a.txt", "base\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		write(t, dir, "a.txt", "side\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		write(t, dir, "a.txt", "main\n")
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "main")
		if _, err := runRealGit(t, dir, "merge", "-q", "--squash", "side"); err == nil {
			t.Fatal("expected squash conflict")
		}
		write(t, dir, "a.txt", "resolved\n")
		return dir
	}
	// Real git commits the path; ours refuses and says what to do first.
	dir := setup()
	before := mustRealGit(t, dir, "ls-files", "-s") + mustRealGit(t, dir, "rev-parse", "HEAD")
	res, err := Exec(context.Background(), dir, []string{"commit", "-q", "-m", "resolved", "--", "a.txt"})
	if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "run git add a.txt") {
		t.Fatalf("commit -- a.txt = %+v, %v; want a refusal", res, err)
	}
	if after := mustRealGit(t, dir, "ls-files", "-s") + mustRealGit(t, dir, "rev-parse", "HEAD"); after != before {
		t.Fatalf("the refused commit changed something:\n%s\nwas\n%s", after, before)
	}
	engine(t, dir, "add", "a.txt")
	engine(t, dir, "commit", "-q", "-m", "resolved")
	if got := mustRealGit(t, dir, "status", "--porcelain"); got != "" {
		t.Fatalf("status after the commit: %q", got)
	}
}

// 8. Under core.filemode=false (Windows default), indexModes snapshots the last
// conflict stage (TheirMode = 100644) instead of OurMode (100755), so `git add`
// on a conflicted executable silently drops its executable mode.
func TestMergeStateAddConflictCoreFilemodeFalseDropsOurExecutableBit(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	setup := func() string {
		dir := t.TempDir()
		mustRealGit(t, dir, "init", "-q", "-b", "main")
		p := filepath.Join(dir, "a.sh")
		if err := os.WriteFile(p, []byte("base\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "base")
		mustRealGit(t, dir, "checkout", "-qb", "side")
		if err := os.WriteFile(p, []byte("side\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "side")
		mustRealGit(t, dir, "checkout", "-q", "main")
		if err := os.WriteFile(p, []byte("main\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
		mustRealGit(t, dir, "add", ".")
		mustRealGit(t, dir, "commit", "-qm", "main")
		mustRealGit(t, dir, "config", "core.filemode", "false")
		if _, err := runRealGit(t, dir, "merge", "-q", "--no-commit", "side"); err == nil {
			t.Fatal("expected conflict")
		}
		if err := os.WriteFile(p, []byte("both\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir, twin := setup(), setup()

	engine(t, dir, "add", "a.sh")
	mustRealGit(t, twin, "add", "a.sh")

	if got, want := mustRealGit(t, dir, "ls-files", "-s"), mustRealGit(t, twin, "ls-files", "-s"); got != want {
		t.Fatalf("ls-files -s:\ngot:\n%swant:\n%s", got, want)
	}
}

// What leaves a merge that is not committed yet is refused or ends the merge;
// nothing may keep MERGE_HEAD and move on.
func TestMergeStateLeavingAMerge(t *testing.T) {
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "A", "GIT_AUTHOR_EMAIL": "a@e",
		"GIT_COMMITTER_NAME": "C", "GIT_COMMITTER_EMAIL": "c@e",
	})
	for _, tc := range []struct {
		args    []string
		refused string // empty: the command works and the merge is over
	}{
		{args: []string{"reset", "--hard"}},
		{args: []string{"reset"}},
		{args: []string{"checkout", "-f", "other"}},
		{args: []string{"reset", "--soft", "HEAD"}, refused: "soft reset in the middle of a merge"},
		{args: []string{"checkout", "other"}, refused: "cannot switch branch while merging"},
		{args: []string{"checkout", "-b", "new", "other"}, refused: "cannot switch branch while merging"},
		{args: []string{"merge", "other"}, refused: "not concluded your merge"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			mustRealGit(t, dir, "init", "-q", "-b", "main")
			write(t, dir, "a", "a\n")
			mustRealGit(t, dir, "add", ".")
			mustRealGit(t, dir, "commit", "-qm", "base")
			for _, b := range []string{"side", "other"} {
				mustRealGit(t, dir, "checkout", "-qb", b, "main")
				write(t, dir, b, b+"\n")
				mustRealGit(t, dir, "add", ".")
				mustRealGit(t, dir, "commit", "-qm", b)
			}
			mustRealGit(t, dir, "checkout", "-q", "main")
			mustRealGit(t, dir, "merge", "-q", "--no-ff", "--no-commit", "side")
			head := mustRealGit(t, dir, "rev-parse", "HEAD")
			res, err := Exec(context.Background(), dir, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(filepath.Join(dir, ".git", "MERGE_HEAD"))
			if tc.refused == "" {
				if res.ExitCode != 0 || statErr == nil {
					t.Fatalf("exit %d %s; MERGE_HEAD left: %v", res.ExitCode, res.Stderr, statErr == nil)
				}
				return
			}
			if res.ExitCode != 128 || !strings.Contains(res.Stderr, tc.refused) || statErr != nil {
				t.Fatalf("exit %d %q; MERGE_HEAD kept: %v", res.ExitCode, res.Stderr, statErr == nil)
			}
			if _, err := os.Stat(filepath.Join(dir, "side")); err != nil || mustRealGit(t, dir, "rev-parse", "HEAD") != head {
				t.Fatalf("the refused command changed the checkout: %v", err)
			}
		})
	}
}

// `add .` covers the folder it runs in, `add -A` the whole tree, and a
// refused add stages nothing.
func TestAddScope(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "."}, "sub/in"},
		{[]string{"add", "-A", "."}, "sub/in"},
		{[]string{"add", "-A", "--", "../other"}, "other/out"},
		{[]string{"add", "-A"}, "other/out sub/in top"},
		{[]string{"add", ".."}, "other/out sub/in top"},
		{[]string{"add", "in", "missing"}, ""},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			dir := t.TempDir()
			mustRealGit(t, dir, "init", "-q", "-b", "main")
			for _, f := range []string{"sub/in", "other/out", "top"} {
				if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(f)), 0o755); err != nil {
					t.Fatal(err)
				}
				write(t, dir, f, "x\n")
			}
			_, _ = Exec(context.Background(), filepath.Join(dir, "sub"), tc.args)
			if got := strings.Join(strings.Fields(mustRealGit(t, dir, "ls-files")), " "); got != tc.want {
				t.Fatalf("staged %q, want %q", got, tc.want)
			}
		})
	}
}
