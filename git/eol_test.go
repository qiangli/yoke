package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// eolRepo has rules of every kind over files of every kind, committed as host
// git stores them.
func eolRepo(t *testing.T) string {
	t.Helper()
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
	})
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	write(t, dir, ".gitattributes", strings.Join([]string{
		"# comment",
		"[attr]win text eol=crlf",
		"* text=auto",
		"*.ps1 text eol=crlf",
		"*.bat eol=crlf",
		"*.cmd win",
		"*.auto text=auto eol=crlf",
		"*.old crlf eol=crlf",
		"*.sh text eol=lf",
		"bad:name x:y",
		"*.png binary eol=crlf",
		"*.neg -text eol=crlf",
		"/top.txt eol=crlf",
		"d/*.txt eol=crlf",
		"**/deep/*.txt eol=crlf",
		"tree/** eol=crlf",
		"[!a]cls.txt eol=crlf",
		"\"sp ace.txt\" eol=crlf",
		"slash/ eol=crlf",
		"later.ps1 eol=lf",
		"unset.ps1 !eol",
		"",
	}, "\n"))
	write(t, dir, "sub/.gitattributes", "*.ps1 -text\n*.txt eol=crlf\nover.sh eol=crlf\n")
	const text, bin = "one\ntwo\n", "\x89PNG\n\x00\x01\n"
	for _, name := range []string{
		"a.ps1", "a.bat", "a.cmd", "a.auto", "a.old", "a.sh", "a.png", "a.neg", "a.txt", "top.txt", "d/top.txt",
		"d/x.txt", "d/e/x.txt", "deep/x.txt", "p/q/deep/x.txt", "tree/a/b", "bcls.txt", "acls.txt", "sp ace.txt", "slash/a",
		"later.ps1", "unset.ps1", "sub/a.ps1", "sub/a.txt", "sub/n/a.txt", "sub/over.sh", "sub/a.bat",
	} {
		write(t, dir, name, text)
	}
	write(t, dir, "bin.auto", bin)
	write(t, dir, "bin.ps1", bin)
	write(t, dir, "nonl.ps1", "one\ntwo")
	write(t, dir, "empty.ps1", "")
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "one")
	hostGit(t, dir, "tag", "one")
	hostGit(t, dir, "reset", "-q", "--hard")
	return dir
}

// storeCR commits files that hold CR although a rule says text, as history
// often has them. Host git calls some of them modified right after a checkout.
func storeCR(t *testing.T, dir string) {
	t.Helper()
	for name, body := range map[string]string{"mixed.ps1": "a\r\nb\n", "crlf.ps1": "a\r\nb\r\n", "mixed.auto": "a\r\nb\n", "crlf.txt": "a\r\n"} {
		id := hostGitInput(t, dir, body, "hash-object", "-w", "--stdin")
		hostGit(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+id+","+name)
	}
	hostGit(t, dir, "commit", "-qm", "stored CR")
}

func sameTree(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	w := map[string]bool{}
	for _, l := range strings.Split(want, "\n") {
		w[l] = true
	}
	for _, l := range strings.Split(got, "\n") {
		if !w[l] {
			t.Errorf("%s: not as host git: %q", what, l)
		}
	}
	if !t.Failed() {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// TestCheckoutEOLMatchesHostGit compares every way files reach the working
// tree with host git's own result, and both gits must call it clean.
func TestCheckoutEOLMatchesHostGit(t *testing.T) {
	needHostGit(t)
	src := eolRepo(t)
	hostGit(t, src, "checkout", "-qb", "next")
	for _, n := range []string{"a.ps1", "a.sh", "a.png", "sub/a.txt"} {
		write(t, src, n, "one\ntwo\nthree\n")
	}
	// Use distinct content for new paths so this tests EOL conversion independently of rename reporting.
	write(t, src, "new/deep/n.txt", "new nested text\n")
	write(t, src, "n.cmd", "new command file\n")
	hostGit(t, src, "rm", "-q", "a.bat")
	hostGit(t, src, "add", ".")
	hostGit(t, src, "commit", "-qm", "two")
	hostGit(t, src, "checkout", "-q", "main")
	hostGit(t, src, "checkout", "-qb", "side")
	write(t, src, "side.ps1", "side\n")
	write(t, src, "a.cmd", "zero\none\ntwo\n")
	hostGit(t, src, "add", ".")
	hostGit(t, src, "commit", "-qm", "side")
	hostGit(t, src, "checkout", "-q", "main")

	hostClone := func(t *testing.T) string {
		d := filepath.Join(t.TempDir(), "h")
		hostGit(t, src, "clone", "-q", src, d)
		hostGit(t, d, "branch", "-q", "next", "origin/next")
		hostGit(t, d, "branch", "-q", "side", "origin/side")
		return d
	}
	for _, c := range []struct {
		name string
		host [][]string
		ours func(t *testing.T, dir string)
	}{
		{"switch and back", [][]string{{"checkout", "-q", "next"}, {"checkout", "-q", "main"}}, func(t *testing.T, d string) {
			engine(t, d, "checkout", "next")
			engine(t, d, "checkout", "main")
		}},
		{"switch", [][]string{{"checkout", "-q", "next"}}, func(t *testing.T, d string) { engine(t, d, "checkout", "next") }},
		{"forced", [][]string{{"checkout", "-q", "-f", "next"}}, func(t *testing.T, d string) { engine(t, d, "checkout", "-f", "next") }},
		{"reset", [][]string{{"reset", "-q", "--hard", "next"}}, func(t *testing.T, d string) { engine(t, d, "reset", "--hard", "next") }},
		{"fast-forward", [][]string{{"merge", "-q", "next"}}, func(t *testing.T, d string) { engine(t, d, "merge", "next") }},
		{"three-way", [][]string{{"merge", "-q", "next"}, {"merge", "-q", "side"}}, func(t *testing.T, d string) {
			engine(t, d, "merge", "next")
			if _, err := Merge(MergeOptions{RepoPath: d, Ref: "side"}); err != nil {
				t.Fatal(err)
			}
		}},
		{"cherry-pick", [][]string{{"cherry-pick", "next"}}, func(t *testing.T, d string) { engine(t, d, "cherry-pick", "next") }},
		{"revert", [][]string{{"checkout", "-q", "side"}, {"revert", "--no-edit", "HEAD"}}, func(t *testing.T, d string) {
			engine(t, d, "checkout", "side")
			engine(t, d, "revert", "--no-edit", "HEAD")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			host, ours := hostClone(t), hostClone(t)
			for _, args := range c.host {
				if out, err := plainGit(t, host, args...); err != nil {
					t.Fatal(out)
				}
			}
			c.ours(t, ours)
			sameTree(t, c.name, treeOf(t, ours), treeOf(t, host))
			bothClean(t, ours, host)
		})
	}
	t.Run("clone", func(t *testing.T) {
		for _, shared := range []bool{false, true} {
			ours := filepath.Join(t.TempDir(), "o")
			if _, err := Clone(CloneOptions{URL: src, Path: ours, Shared: shared}); err != nil {
				t.Fatal(err)
			}
			host := hostClone(t)
			sameTree(t, "clone", treeOf(t, ours), treeOf(t, host))
			bothClean(t, ours, host)
		}
	})
	t.Run("clone with stored CR", func(t *testing.T) {
		cr := filepath.Join(t.TempDir(), "cr")
		hostGit(t, src, "clone", "-q", src, cr)
		storeCR(t, cr)
		ours, host := filepath.Join(t.TempDir(), "o"), filepath.Join(t.TempDir(), "h")
		if _, err := Clone(CloneOptions{URL: cr, Path: ours}); err != nil {
			t.Fatal(err)
		}
		hostGit(t, cr, "clone", "-q", cr, host)
		sameTree(t, "clone", treeOf(t, ours), treeOf(t, host))
	})
	t.Run("worktree add", func(t *testing.T) {
		repo, ours, host := hostClone(t), filepath.Join(t.TempDir(), "o"), filepath.Join(t.TempDir(), "h")
		engine(t, repo, "worktree", "add", ours, "next")
		hostGit(t, repo, "worktree", "add", "-q", "--detach", host, "next")
		bothClean(t, ours, host)
		for _, d := range []string{ours, host} {
			if err := os.Remove(filepath.Join(d, ".git")); err != nil {
				t.Fatal(err)
			}
		}
		sameTree(t, "worktree add", treeOf(t, ours), treeOf(t, host))
	})
	t.Run("checkout -- file", func(t *testing.T) {
		host, ours := hostClone(t), hostClone(t)
		for _, d := range []string{host, ours} {
			if err := os.Remove(filepath.Join(d, "a.ps1")); err != nil {
				t.Fatal(err)
			}
			write(t, d, "sub/a.txt", "changed\n")
		}
		hostGit(t, host, "checkout", "--", "a.ps1", "sub/a.txt")
		engine(t, ours, "checkout", "--", "a.ps1")
		engine(t, ours, "checkout", "--", "sub/a.txt")
		sameTree(t, "checkout -- file", treeOf(t, ours), treeOf(t, host))
		bothClean(t, ours, host)
	})
	t.Run("stash", func(t *testing.T) {
		host, ours := hostClone(t), hostClone(t)
		for _, d := range []string{host, ours} {
			write(t, d, "a.ps1", "work\r\ntwo\r\n")
		}
		hostGit(t, host, "stash", "-q")
		engine(t, ours, "stash")
		sameTree(t, "stash", treeOf(t, ours), treeOf(t, host))
		bothClean(t, ours, host)
		engine(t, ours, "stash", "pop")
		if got, _ := os.ReadFile(filepath.Join(ours, "a.ps1")); string(got) != "work\r\ntwo\r\n" {
			t.Errorf("popped %q", got)
		}
		hostGit(t, ours, "commit", "-qam", "popped")
		if got := hostGit(t, ours, "show", "HEAD:a.ps1"); got != "work\ntwo\n" {
			t.Errorf("stored %q", got)
		}
	})
	t.Run("apply", func(t *testing.T) {
		host, ours := hostClone(t), hostClone(t)
		patch := filepath.Join(t.TempDir(), "p")
		write(t, filepath.Dir(patch), "p", hostGit(t, host, "diff", "main", "next", "--", "a.ps1", "a.sh", "n.cmd", "a.bat"))
		hostGit(t, host, "apply", patch)
		engine(t, ours, "apply", patch)
		sameTree(t, "apply", treeOf(t, ours), treeOf(t, host))
	})
}

// bothClean compares the status of host git and ours in the tree we wrote with
// the one host git reports in its own.
func bothClean(t *testing.T, ours, host string) {
	t.Helper()
	want := hostGit(t, host, "status", "--porcelain")
	if got := hostGit(t, ours, "status", "--porcelain"); got != want {
		t.Errorf("host git status:\n%swant\n%s", got, want)
	}
	res, err := Exec(context.Background(), ours, []string{"status", "--porcelain"})
	if err != nil || res.Stdout != want {
		t.Errorf("our status: %v %+v\nwant\n%s", err, res, want)
	}
}

// TestAddEOLMatchesHostGit writes CRLF everywhere, then compares what add,
// commit -a, diff, status and hash-object make of it.
func TestAddEOLMatchesHostGit(t *testing.T) {
	needHostGit(t)
	src := eolRepo(t)
	names := strings.Split(strings.TrimSuffix(hostGit(t, src, "ls-files", "-z"), "\x00"), "\x00")
	for _, how := range []string{"engine add -A", "engine add file", "typed add all", "engine commit -a", "typed commit -a", "engine commit path"} {
		t.Run(how, func(t *testing.T) {
			host, ours := filepath.Join(t.TempDir(), "h"), filepath.Join(t.TempDir(), "o")
			for _, d := range []string{host, ours} {
				hostGit(t, src, "clone", "-q", src, d)
				for _, n := range names {
					if filepath.Base(n) != ".gitattributes" {
						write(t, d, n, "one\r\ntwo\r\nedited\r\n")
					}
				}
				if strings.Contains(how, "add") {
					write(t, d, "new.ps1", "n\r\n")
					write(t, d, "new.neg", "n\r\n")
					write(t, d, "sub/new.sh", "n\r\n")
				}
			}
			for _, n := range []string{"a.ps1", "a.neg", "sub/a.ps1"} {
				if h, err := Exec(context.Background(), ours, []string{"hash-object", n}); err != nil || h.Stdout != hostGit(t, host, "hash-object", n) {
					t.Errorf("hash-object %s: %v %+v", n, err, h)
				}
			}
			switch how {
			case "engine add -A":
				hostGit(t, host, "add", "-A")
				engine(t, ours, "add", "-A")
			case "engine add file":
				hostGit(t, host, "add", "a.ps1", "sub/a.ps1", "new.ps1")
				engine(t, ours, "add", "a.ps1", "sub/a.ps1", "new.ps1")
			case "typed add all":
				hostGit(t, host, "add", "-A")
				if _, err := Add(AddOptions{RepoPath: ours, All: true}); err != nil {
					t.Fatal(err)
				}
			case "engine commit -a":
				hostGit(t, host, "commit", "-qam", "m")
				engine(t, ours, "commit", "-a", "-m", "m")
			case "typed commit -a":
				hostGit(t, host, "commit", "-qam", "m")
				if _, err := Commit(CommitOptions{RepoPath: ours, All: true, Message: "m"}); err != nil {
					t.Fatal(err)
				}
			case "engine commit path":
				hostGit(t, host, "commit", "-qm", "m", "--", "a.ps1", "sub")
				engine(t, ours, "commit", "-m", "m", "--", "a.ps1", "sub")
			}
			sameTree(t, how, hostGit(t, ours, "ls-files", "-s"), hostGit(t, host, "ls-files", "-s"))
			bothClean(t, ours, host)
		})
	}
}

// TestDiffEOLMatchesHostGit: a CRLF file differs only where it was edited.
func TestDiffEOLMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := keepRepo(t)
	write(t, dir, ".gitattributes", "*.ps1 text eol=crlf\n")
	write(t, dir, "a.ps1", "one\r\ntwo\r\nthree\r\n")
	hostGit(t, dir, "add", ".gitattributes", "a.ps1")
	hostGit(t, dir, "commit", "-qm", "ps1")
	write(t, dir, "a.ps1", "one\r\nTWO\r\nthree\r\n")
	for _, args := range [][]string{{"diff"}, {"diff", "--stat"}, {"status", "--porcelain"}} {
		res, err := Exec(context.Background(), dir, args)
		if want := hostGit(t, dir, args...); err != nil || res.Stdout != want {
			t.Errorf("%v: %v %+v\nwant\n%s", args, err, res, want)
		}
	}
}

func TestSafeCRLF(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, tc := range []struct{ mode, safe, data string }{
		{"input", "true", "one\r\ntwo\r\n"}, {"input", "true", "one\r\ntwo\n"},
		{"true", "true", "one\ntwo\n"}, {"true", "true", "one\ntwo\r\n"},
		{"true", "warn", "one\ntwo\n"}, {"input", "", "one\r\ntwo\r\n"},
		{"input", "false", "one\r\n"}, {"true", "true", "binary\x00\n"},
		{"input", "true", "one\n"}, {"true", "true", "one\r\n"},
	} {
		t.Run(tc.mode+"-"+tc.safe, func(t *testing.T) {
			d := setupTestRepo(t)
			runHostApply(t, d, "config", "core.autocrlf", tc.mode)
			if tc.safe != "" {
				runHostApply(t, d, "config", "core.safecrlf", tc.safe)
			}
			write(t, d, "a", "unchanged")
			write(t, d, "b", tc.data)
			before := runHostApply(t, d, "ls-files", "--stage")
			args := []string{"add", "a", "b"}
			r, err := Exec(t.Context(), d, args)
			after := runHostApply(t, d, "ls-files", "--stage")
			runHostApply(t, d, "reset", "-q")
			_, stderr, code := hostGitCode(t, d, args...)
			if err != nil || r.ExitCode != code || r.Stderr != stderr {
				t.Errorf("got %+v %v, want %d %q", r, err, code, stderr)
			}
			if code != 0 && before != after {
				t.Error("partial staging")
			}
			if want := runHostApply(t, d, "ls-files", "--stage"); after != want {
				t.Errorf("index %q want %q", after, want)
			}
		})
	}
}

func TestSafeCRLFTracked(t *testing.T) {
	for _, args := range [][]string{{"commit", "-am", "new"}, {"commit", "-m", "new", "hello.txt"}, {"update-index", "hello.txt"}, {"add", "-u"}, {"diff"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			d := setupTestRepo(t)
			write(t, d, "hello.txt", "changed\r\n")
			before := runHostApply(t, d, "write-tree")
			head := runHostApply(t, d, "rev-parse", "HEAD")
			args := append([]string{"-c", "core.safecrlf=true", "-c", "core.autocrlf=input"}, args...)
			r, err := Exec(t.Context(), d, args)
			if before != runHostApply(t, d, "write-tree") || head != runHostApply(t, d, "rev-parse", "HEAD") {
				t.Fatal("changed index or HEAD")
			}
			_, stderr, code := hostGitCode(t, d, args...)
			if err != nil || r.ExitCode != code || r.Stderr != stderr {
				t.Errorf("got %+v %v, want %d %q", r, err, code, stderr)
			}
		})
	}
}
