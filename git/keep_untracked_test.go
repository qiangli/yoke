package git

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// keepRepo has two commits on main and a side branch, and holds work that no
// commit has: untracked files at the top, beside tracked files and in new
// folders, and ignored ones.
func keepRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "config", "user.name", "t")
	hostGit(t, dir, "config", "user.email", "t@t")
	hostGit(t, dir, "config", "commit.gpgsign", "false")
	write(t, dir, ".gitignore", ".env\nbuild/\n")
	write(t, dir, "f", "one\n")
	write(t, dir, "d/f", "one\n")
	write(t, dir, "gone/f", "one\n")
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "one")
	hostGit(t, dir, "branch", "side")
	write(t, dir, "f", "two\n")
	write(t, dir, "later", "two\n")
	hostGit(t, dir, "rm", "-q", "gone/f")
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "two")
	hostGit(t, dir, "init", "-q", "--bare", ".git/remote")
	hostGit(t, dir, "remote", "add", "origin", filepath.Join(dir, ".git", "remote"))
	hostGit(t, dir, "push", "-q", "origin", "main")
	hostGit(t, dir, "branch", "-q", "-u", "origin/main")

	write(t, dir, "new", "work\n")
	write(t, dir, "d/new", "work\n")
	write(t, dir, "x/y/new", "work\n")
	write(t, dir, ".env", "secret\n")
	write(t, dir, "x/.env", "secret\n")
	write(t, dir, "build/out", "built\n")
	hostGit(t, dir, "init", "-q", "nested")
	write(t, dir, "nested/new", "work\n")
	return dir
}

// treeOf lists every file and symlink below dir outside .git, with content.
func treeOf(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			b.WriteString(rel + " -> " + target + "\n")
			return err
		}
		data, err := os.ReadFile(path)
		b.WriteString(rel + "=" + string(data))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// The commands that move the working tree leave the same files behind as
// real git, whatever no commit has. go-git's own hard reset deletes them.
func TestUntrackedAndIgnoredFilesAreKept(t *testing.T) {
	needHostGit(t)
	none := func(*testing.T, string) {}
	dirty := func(t *testing.T, dir string) {
		write(t, dir, "f", "changed\n")
		write(t, dir, "staged", "staged\n")
		hostGit(t, dir, "add", "f", "staged")
		write(t, dir, "d/f", "changed\n")
		if err := os.Remove(filepath.Join(dir, "later")); err != nil {
			t.Fatal(err)
		}
	}
	behind := func(t *testing.T, dir string) { hostGit(t, dir, "reset", "-q", "--hard", "HEAD~1") }
	diverged := func(t *testing.T, dir string) {
		hostGit(t, dir, "checkout", "-q", "side")
		write(t, dir, "d/f", "side\n")
		hostGit(t, dir, "commit", "-qam", "side")
	}
	// A tracked folder is replaced by a link to one outside the tree.
	linked := func(t *testing.T, dir string) {
		if runtime.GOOS == "windows" {
			t.Skip("needs symlinks")
		}
		write(t, dir, ".git/outside/f", "outside\n")
		if err := os.RemoveAll(filepath.Join(dir, "gone")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(".git", "outside"), filepath.Join(dir, "gone")); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
		args  string
	}{
		{"clean", none, "reset --hard"},
		{"dirty", dirty, "reset --hard"},
		{"back", dirty, "reset --hard HEAD~1"},
		{"forward", behind, "reset --hard origin/main"},
		{"untracked in the way", func(t *testing.T, dir string) {
			behind(t, dir)
			write(t, dir, "later", "work\n")
		}, "reset --hard origin/main"},
		{"folder in the way", func(t *testing.T, dir string) {
			behind(t, dir)
			write(t, dir, "later/new", "work\n")
		}, "reset --hard origin/main"},
		{"file in the way of a folder", func(t *testing.T, dir string) {
			write(t, dir, "gone", "work\n")
		}, "reset --hard side"},
		{"tracked file became a folder", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "f")); err != nil {
				t.Fatal(err)
			}
			write(t, dir, "f/new", "work\n")
		}, "reset --hard"},
		{"removed file became a folder", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "later")); err != nil {
				t.Fatal(err)
			}
			write(t, dir, "later/new", "work\n")
		}, "reset --hard HEAD~1"},
		{"no longer tracked", func(t *testing.T, dir string) {
			hostGit(t, dir, "rm", "-q", "--cached", "later")
		}, "reset --hard HEAD~1"},
		{"tracked and ignored", func(t *testing.T, dir string) {
			hostGit(t, dir, "add", "-f", ".env")
			hostGit(t, dir, "commit", "-qm", "env")
			write(t, dir, ".env", "changed\n")
		}, "reset --hard"},
		{"nothing tracked", func(t *testing.T, dir string) {
			hostGit(t, dir, "rm", "-rq", "--cached", ".")
			hostGit(t, dir, "commit", "-qm", "empty")
		}, "reset --hard"},
		{"link instead of a folder", func(t *testing.T, dir string) {
			behind(t, dir)
			linked(t, dir)
		}, "reset --hard"},
		{"link instead of a folder that goes", func(t *testing.T, dir string) {
			behind(t, dir)
			linked(t, dir)
		}, "reset --hard origin/main"},
		{"link where a folder comes", linked, "reset --hard side"},
		{"forced over a link", linked, "checkout -f side"},
		{"mixed", dirty, "reset"},
		{"soft", dirty, "reset --soft HEAD~1"},
		{"stash", dirty, "stash"},
		{"branch", none, "checkout side"},
		{"detached", none, "checkout HEAD~1"},
		{"forced", dirty, "checkout -f side"},
		{"forced, detached", dirty, "checkout -f HEAD~1"},
		{"forced, new branch", dirty, "checkout -f -b fresh"},
		{"forced, reset branch", dirty, "checkout -f -B side HEAD~1"},
		{"switch", none, "switch side"},
		{"switch to a new branch", none, "switch -c fresh"},
		{"fast-forward", behind, "merge origin/main"},
		{"fast-forward with local changes", func(t *testing.T, dir string) {
			behind(t, dir)
			write(t, dir, "d/f", "changed\n")
		}, "merge origin/main"},
		{"merge", diverged, "merge --no-edit main"},
		{"merge over an untracked file", func(t *testing.T, dir string) {
			behind(t, dir)
			write(t, dir, "later", "work\n")
		}, "merge origin/main"},
		{"pull", behind, "pull --ff-only origin main"},
		{"cherry-pick", diverged, "cherry-pick main"},
		{"revert", none, "revert --no-edit HEAD"},
		{"rebase", diverged, "rebase main"},
	} {
		t.Run(tc.name+": "+tc.args, func(t *testing.T) {
			ours, theirs := keepRepo(t), keepRepo(t)
			tc.setup(t, ours)
			tc.setup(t, theirs)
			args := strings.Fields(tc.args)
			before := treeOf(t, ours)
			res, err := Exec(context.Background(), ours, args)
			if err != nil {
				// Handed over to a host git: nothing may have changed.
				if after := treeOf(t, ours); after != before {
					t.Fatalf("not served, but files changed from:\n%s\nto:\n%s", before, after)
				}
				t.Logf("not served: %v", err)
				return
			}
			if _, err := os.Lstat(filepath.Join(ours, ".git", "outside")); err == nil {
				if data, err := os.ReadFile(filepath.Join(ours, ".git", "outside", "f")); err != nil || string(data) != "outside\n" {
					t.Errorf("the file behind the link is %q, %v", data, err)
				}
			}
			_, _, code := hostGitCode(t, theirs, args...)
			if (res.ExitCode == 0) != (code == 0) {
				t.Errorf("exit %d (%s), git %d", res.ExitCode, res.Stderr, code)
			}
			if got, want := treeOf(t, ours), treeOf(t, theirs); got != want {
				t.Errorf("files are:\n%s\ngit leaves:\n%s", got, want)
			}
			if got, want := hostGit(t, ours, "status", "--porcelain", "--ignored"), hostGit(t, theirs, "status", "--porcelain", "--ignored"); got != want {
				t.Errorf("status is:\n%s\ngit has:\n%s", got, want)
			}
		})
	}
}

// The typed calls, which the src and shape packages use, keep them too.
func TestTypedCallsKeepUntrackedFiles(t *testing.T) {
	needHostGit(t)
	for name, call := range map[string]func(dir string) error{
		"Reset": func(dir string) error {
			_, err := Reset(ResetOpts{RepoPath: dir, Mode: ResetHard, Commit: "HEAD~1"})
			return err
		},
		"Checkout": func(dir string) error {
			_, err := Checkout(CheckoutOptions{RepoPath: dir, Branch: "side"})
			return err
		},
		"Pull": func(dir string) error {
			hostGit(t, dir, "reset", "-q", "--hard", "HEAD~1")
			_, err := Pull(PullOptions{RepoPath: dir, Remote: "origin", Branch: "main"})
			return err
		},
		"Merge": func(dir string) error {
			hostGit(t, dir, "reset", "-q", "--hard", "HEAD~1")
			_, err := Merge(MergeOptions{RepoPath: dir, Ref: "origin/main"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := keepRepo(t)
			if err := call(dir); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"new", "d/new", "x/y/new", ".env", "x/.env", "build/out", "nested/new"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					t.Errorf("%s is lost", f)
				}
			}
		})
	}
}
