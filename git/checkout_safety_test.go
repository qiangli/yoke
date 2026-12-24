package git

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Local work must survive every checkout, or the checkout must refuse and
// change nothing (umbrella todo 676ed25e). Each case runs in three clones:
// host git, the argv engine and the library function Checkout, and compares
// HEAD, refs, the index and every file with host git.

// checkoutSafetySeed: main (current), same (= main), old (its parent, in
// which only s differs) and conf, which differs from main in every way a
// checkout has to write: content, new path, removed path, exec bit, symlink,
// file to directory and directory to file.
func checkoutSafetySeed(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) { t.Helper(); hostGit(t, dir, args...) }
	run("init", "-q", "-b", "main", ".")
	run("config", "user.email", "t@example.com")
	run("config", "user.name", "T")
	for name, data := range map[string]string{
		"f": "one\n", "d": "del\n", "s": "same\n", "gone": "gone\n", "x.sh": "#!/bin/sh\n",
		"link": "plain\n", "swapf": "file\n", "swapd/a": "a\n", "swapd/b/c": "c\n", ".gitignore": "*.ign\n",
	} {
		write(t, dir, name, data)
	}
	run("add", ".")
	run("commit", "-qm", "c1")
	write(t, dir, "s", "two\n")
	run("commit", "-qam", "c2")
	run("branch", "same")
	run("branch", "old", "HEAD~1")
	run("checkout", "-q", "-b", "conf")
	write(t, dir, "f", "conf\n")
	write(t, dir, "new/file", "new\n")
	write(t, dir, "forced.ign", "tracked\n")
	run("rm", "-q", "gone", "link", "swapf", "swapd/a", "swapd/b/c")
	write(t, dir, "swapf/inner", "inner\n")
	write(t, dir, "swapd", "now a file\n")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(filepath.Join(dir, "x.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("f", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	run("add", "-A", "-f", ".")
	run("commit", "-qm", "conf")
	run("checkout", "-q", "main")
	return dir
}

// checkoutState is everything a checkout may change, as text.
func checkoutState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	head, err := os.ReadFile(filepath.Join(dir, ".git", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	b.WriteString("HEAD " + string(head))
	b.WriteString(hostGit(t, dir, "show-ref", "--head"))
	b.WriteString(hostGit(t, dir, "ls-files", "--stage"))
	b.WriteString(hostGit(t, dir, "status", "--porcelain", "--untracked-files=all"))
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			b.WriteString("dir " + rel + "\n")
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			b.WriteString("link " + rel + " -> " + target + "\n")
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			exec := ""
			if info.Mode()&0o111 != 0 {
				exec = " exec"
			}
			b.WriteString("file " + rel + exec + " " + string(data) + "\n")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// checkoutSafetyClone copies the seed with all its branches.
func checkoutSafetyClone(t *testing.T, seed string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(seed)); err != nil {
		t.Fatal(err)
	}
	hostGit(t, dir, "status") // refresh the copied index's stat data
	return dir
}

type checkoutLocal struct {
	name string
	make func(t *testing.T, dir string)
}

func checkoutLocals() []checkoutLocal {
	rm := func(t *testing.T, dir, name string) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return []checkoutLocal{
		{"clean", func(*testing.T, string) {}},
		{"staged", func(t *testing.T, d string) {
			write(t, d, "f", "one\nmine\n")
			write(t, d, "g", "mine\n")
			hostGit(t, d, "add", "f", "g")
		}},
		{"staged unrelated", func(t *testing.T, d string) {
			write(t, d, "d", "mine\n")
			write(t, d, "g", "mine\n")
			hostGit(t, d, "add", "d", "g")
		}},
		{"staged same as target", func(t *testing.T, d string) {
			write(t, d, "f", "conf\n")
			hostGit(t, d, "add", "f")
		}},
		{"unstaged", func(t *testing.T, d string) { write(t, d, "f", "one\nmine\n") }},
		{"unstaged unrelated", func(t *testing.T, d string) { write(t, d, "d", "mine\n") }},
		{"staged and unstaged", func(t *testing.T, d string) {
			write(t, d, "d", "mine\n")
			hostGit(t, d, "add", "d")
			write(t, d, "d", "mine\nmore\n")
		}},
		{"staged deletion", func(t *testing.T, d string) { hostGit(t, d, "rm", "-q", "d") }},
		{"staged deletion in the way", func(t *testing.T, d string) { hostGit(t, d, "rm", "-q", "f") }},
		{"staged deletion, file kept", func(t *testing.T, d string) { hostGit(t, d, "rm", "-q", "--cached", "d") }},
		{"unstaged deletion", func(t *testing.T, d string) { rm(t, d, "d") }},
		{"unstaged deletion in the way", func(t *testing.T, d string) { rm(t, d, "f") }},
		{"untracked", func(t *testing.T, d string) { write(t, d, "u", "mine\n") }},
		{"untracked in the way", func(t *testing.T, d string) { write(t, d, "new/file", "mine\n") }},
		{"untracked file where a directory goes", func(t *testing.T, d string) { write(t, d, "new", "mine\n") }},
		{"untracked in a directory that becomes a file", func(t *testing.T, d string) { write(t, d, "swapd/mine", "mine\n") }},
		{"ignored", func(t *testing.T, d string) { write(t, d, "keep.ign", "mine\n") }},
		{"ignored in the way", func(t *testing.T, d string) { write(t, d, "forced.ign", "mine\n") }},
	}
}

func TestCheckoutKeepsLocalWork(t *testing.T) {
	needHostGit(t)
	t.Setenv("LC_ALL", "C")
	seed := checkoutSafetySeed(t)
	forms := []struct {
		args []string
		lib  *CheckoutOptions // the same request through the library, if it has one
	}{
		{[]string{"checkout", "-b", "x"}, &CheckoutOptions{Branch: "x", Create: true}},
		{[]string{"checkout", "-B", "x"}, &CheckoutOptions{Branch: "x", Force: true}},
		{[]string{"checkout", "-b", "x", "old"}, nil},
		{[]string{"checkout", "-B", "x", "old"}, nil},
		{[]string{"checkout", "-b", "x", "conf"}, nil},
		{[]string{"checkout", "-B", "x", "conf"}, nil},
		{[]string{"checkout", "-b", "old"}, &CheckoutOptions{Branch: "old", Create: true}},
		{[]string{"checkout", "-B", "old"}, &CheckoutOptions{Branch: "old", Force: true}},
		{[]string{"checkout", "-B", "main", "old"}, nil},
		{[]string{"checkout", "-B", "main", "conf"}, nil},
		{[]string{"checkout", "same"}, &CheckoutOptions{Branch: "same"}},
		{[]string{"checkout", "old"}, &CheckoutOptions{Branch: "old"}},
		{[]string{"checkout", "conf"}, &CheckoutOptions{Branch: "conf"}},
		{[]string{"checkout", "main~1"}, &CheckoutOptions{Branch: "main~1"}},
		{[]string{"checkout", "conf~0"}, &CheckoutOptions{Branch: "conf~0"}},
		{[]string{"switch", "same"}, nil},
		{[]string{"switch", "conf"}, nil},
		{[]string{"switch", "-c", "x"}, nil},
		{[]string{"switch", "-c", "x", "old"}, nil},
		{[]string{"switch", "-c", "x", "conf"}, nil},
		{[]string{"switch", "-C", "old", "conf"}, nil},
	}
	for _, local := range checkoutLocals() {
		for _, form := range forms {
			t.Run(local.name+"/"+strings.Join(form.args, " "), func(t *testing.T) {
				t.Parallel()
				host := checkoutSafetyClone(t, seed)
				local.make(t, host)
				_, diag, code := hostGitCode(t, host, form.args...)
				want := checkoutState(t, host)

				check := func(engine string, run func(dir string) (refused bool, msg string)) {
					t.Helper()
					dir := checkoutSafetyClone(t, seed)
					local.make(t, dir)
					before := checkoutState(t, dir)
					refused, msg := run(dir)
					got := checkoutState(t, dir)
					if refused && got != before {
						t.Errorf("%s refused (%s) but changed the repository:\n--- before\n%s\n--- after\n%s", engine, msg, before, got)
					}
					if refused != (code != 0) {
						t.Errorf("%s refused = %v (%s), host exit %d: %s", engine, refused, msg, code, diag)
					} else if got != want {
						t.Errorf("%s left:\n%s\n--- host git:\n%s", engine, got, want)
					}
				}
				check("engine", func(dir string) (bool, string) {
					res, err := Exec(t.Context(), dir, form.args)
					if err != nil {
						return true, err.Error()
					}
					return res.ExitCode != 0, res.Stderr
				})
				if form.lib != nil {
					check("library", func(dir string) (bool, string) {
						opts := *form.lib
						opts.RepoPath = dir
						if _, err := Checkout(opts); err != nil {
							return true, err.Error()
						}
						return false, ""
					})
				}
			})
		}
	}
}

// corruptBlob makes the loose object rev names unreadable but present.
func corruptBlob(t *testing.T, dir, rev string) {
	t.Helper()
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	commitRev, name, _ := strings.Cut(rev, ":")
	commit, err := resolveCommit(repo, commitRev)
	if err != nil {
		t.Fatal(err)
	}
	file, err := commit.File(name)
	if err != nil {
		t.Fatal(err)
	}
	hash := file.Hash.String()
	object := filepath.Join(dir, ".git", "objects", hash[:2], hash[2:])
	if err := os.Chmod(object, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(object, []byte("not an object"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A write that fails half way leaves HEAD, the refs and the index alone, and
// the message lists the files to put back; doing that restores the checkout.
func TestCheckoutPartialWriteKeepsHead(t *testing.T) {
	needHostGit(t)
	for _, args := range [][]string{
		{"checkout", "bad"}, {"checkout", "bad~0"}, {"checkout", "-b", "x", "bad"},
		{"checkout", "-B", "other", "bad"}, {"switch", "-c", "x", "bad"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := t.TempDir()
			hostGit(t, dir, "init", "-q", "-b", "main", ".")
			hostGit(t, dir, "config", "user.email", "t@example.com")
			hostGit(t, dir, "config", "user.name", "T")
			for _, name := range []string{"a", "gone", "z"} {
				write(t, dir, name, "one\n")
			}
			hostGit(t, dir, "add", ".")
			hostGit(t, dir, "commit", "-qm", "c1")
			hostGit(t, dir, "branch", "other")
			hostGit(t, dir, "checkout", "-q", "-b", "bad")
			write(t, dir, "a", "two\n")
			write(t, dir, "b", "new\n")
			write(t, dir, "z", "broken\n")
			hostGit(t, dir, "rm", "-q", "gone")
			hostGit(t, dir, "add", ".")
			hostGit(t, dir, "commit", "-qm", "c2")
			hostGit(t, dir, "checkout", "-q", "main")
			corruptBlob(t, dir, "bad:z")
			before := checkoutState(t, dir)

			res, err := Exec(t.Context(), dir, args)
			if err != nil || res.ExitCode != 1 {
				t.Fatalf("got %+v, %v, want exit 1", res, err)
			}
			for _, want := range []string{"HEAD, the branches and the index were not changed", "remove them:\n\tb\n", "git checkout -- FILE:\n\tgone\n\ta\n\tz\n"} {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("message lacks %q:\n%s", want, res.Stderr)
				}
			}
			if err := os.Remove(filepath.Join(dir, "b")); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"gone", "a", "z"} {
				mustExec(t, dir, "checkout", "--", name)
			}
			if after := checkoutState(t, dir); after != before {
				t.Errorf("not restored:\n--- before\n%s\n--- after\n%s", before, after)
			}
		})
	}
}

// States that need their own setup, each compared with host git.
func TestCheckoutSpecialStatesMatchHostGit(t *testing.T) {
	needHostGit(t)
	t.Setenv("LC_ALL", "C")
	seed := checkoutSafetySeed(t)
	symlink := func(t *testing.T, target, path string) {
		t.Helper()
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlink: %v", err)
		}
	}
	for _, tc := range []struct {
		name string
		make func(t *testing.T, dir string)
		args []string
	}{
		{"branch in another worktree", func(t *testing.T, d string) {
			hostGit(t, d, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "conf")
		}, []string{"checkout", "conf"}},
		{"reset a branch in another worktree", func(t *testing.T, d string) {
			hostGit(t, d, "worktree", "add", "-q", filepath.Join(t.TempDir(), "wt"), "conf")
		}, []string{"checkout", "-B", "conf", "main"}},
		{"from detached HEAD", func(t *testing.T, d string) {
			hostGit(t, d, "checkout", "-q", "--detach", "old")
			write(t, d, "d", "mine\n")
			hostGit(t, d, "add", "d")
		}, []string{"checkout", "conf"}},
		{"new branch from detached HEAD", func(t *testing.T, d string) {
			hostGit(t, d, "checkout", "-q", "--detach", "old")
			write(t, d, "f", "mine\n")
			hostGit(t, d, "add", "f")
		}, []string{"checkout", "-b", "x"}},
		{"conflict from detached HEAD", func(t *testing.T, d string) {
			hostGit(t, d, "checkout", "-q", "--detach", "old")
			write(t, d, "f", "mine\n")
			hostGit(t, d, "add", "f")
		}, []string{"checkout", "conf"}},
		{"unmerged index", func(t *testing.T, d string) {
			hostGit(t, d, "checkout", "-q", "-b", "side")
			write(t, d, "f", "side\n")
			hostGit(t, d, "commit", "-qam", "side")
			hostGitCode(t, d, "merge", "-q", "conf")
		}, []string{"checkout", "main"}},
		{"only the exec bit changed", func(t *testing.T, d string) {
			if runtime.GOOS == "windows" {
				t.Skip("no exec bit")
			}
			if err := os.Chmod(filepath.Join(d, "f"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, []string{"checkout", "conf"}},
		{"tracked directory replaced by a symlink", func(t *testing.T, d string) {
			write(t, d, "keep.ign/a", "a\n")
			write(t, d, "keep.ign/b/c", "c\n")
			if err := os.RemoveAll(filepath.Join(d, "swapd")); err != nil {
				t.Fatal(err)
			}
			symlink(t, "keep.ign", filepath.Join(d, "swapd"))
		}, []string{"checkout", "conf"}},
		{"symlink where a new directory goes", func(t *testing.T, d string) {
			write(t, d, "keep.ign/file", "mine\n")
			symlink(t, "keep.ign", filepath.Join(d, "new"))
		}, []string{"checkout", "conf"}},
		{"tracked file replaced by a directory", func(t *testing.T, d string) {
			if err := os.Remove(filepath.Join(d, "f")); err != nil {
				t.Fatal(err)
			}
			write(t, d, "f/mine", "mine\n")
		}, []string{"checkout", "conf"}},
		{"removed file replaced by a directory", func(t *testing.T, d string) {
			if err := os.Remove(filepath.Join(d, "gone")); err != nil {
				t.Fatal(err)
			}
			write(t, d, "gone/mine", "mine\n")
		}, []string{"checkout", "conf"}},
		{"nested repository in the way", func(t *testing.T, d string) {
			write(t, d, "new/file", "mine\n")
			hostGit(t, filepath.Join(d, "new"), "init", "-q")
		}, []string{"checkout", "conf"}},
		{"untracked name that differs in case", func(t *testing.T, d string) {
			write(t, d, "NEW/FILE", "mine\n")
		}, []string{"checkout", "conf"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host, own := checkoutSafetyClone(t, seed), checkoutSafetyClone(t, seed)
			tc.make(t, host)
			tc.make(t, own)
			before := checkoutState(t, own)
			_, diag, code := hostGitCode(t, host, tc.args...)
			res, err := Exec(t.Context(), own, tc.args)
			if err != nil {
				t.Fatal(err)
			}
			got := checkoutState(t, own)
			if (res.ExitCode != 0) != (code != 0) {
				t.Fatalf("exit %d (%s), host %d (%s)", res.ExitCode, res.Stderr, code, diag)
			}
			if code != 0 && got != before {
				t.Errorf("refused but changed the repository:\n%s\n--- before\n%s", got, before)
			}
			if want := checkoutState(t, host); got != want {
				t.Errorf("left:\n%s\n--- host git:\n%s", got, want)
			}
		})
	}
}
