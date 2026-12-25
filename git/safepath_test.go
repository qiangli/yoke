package git

import (
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A commit with a name that must not be written is refused before anything
// changes, by every command that moves the working tree to it.

// treeSpec is one raw tree entry; a nil sub is a file.
type treeSpec struct {
	mode, name, data string
	sub              []treeSpec
}

func file(name string) treeSpec { return treeSpec{mode: "100755", name: name, data: "added\n"} }
func dir(name string, sub ...treeSpec) treeSpec {
	return treeSpec{mode: "40000", name: name, sub: sub}
}

func hostGitInput(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func writeRawTree(t *testing.T, repo string, entries []treeSpec) string {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		var hash string
		if e.sub != nil {
			hash = writeRawTree(t, repo, e.sub)
		} else {
			hash = hostGitInput(t, repo, e.data, "hash-object", "-w", "--stdin")
		}
		raw, err := hex.DecodeString(hash)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s %s\x00%s", e.mode, e.name, raw)
	}
	return hostGitInput(t, repo, b.String(), "hash-object", "-w", "-t", "tree", "--literally", "--stdin")
}

// wholeState reads every file below top except what a fetch may add.
func wholeState(t *testing.T, top string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(top, p)
		slash := filepath.ToSlash(rel)
		if strings.HasSuffix(slash, ".git/objects") || strings.HasSuffix(slash, ".git/refs/remotes") {
			return filepath.SkipDir
		}
		if d.Name() == "FETCH_HEAD" || d.Name() == "ORIG_HEAD" {
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			fmt.Fprintf(&b, "dir %s\n", slash)
		case info.Mode()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			fmt.Fprintf(&b, "link %s -> %s\n", slash, target)
		default:
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "file %s %v %x\n", slash, info.Mode().Perm(), data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestUnsafePathsAreRefused(t *testing.T) {
	needHostGit(t)
	type caseSpec struct {
		name    string
		entries []treeSpec
		safe    bool
	}
	link := func(name string) treeSpec { return treeSpec{mode: "120000", name: name, data: "../outside"} }
	cases := []caseSpec{
		{"plain", []treeSpec{dir("plain", file("added"))}, true},
		{"dir .git", []treeSpec{dir(".git", file("added"))}, false},
		{"dir .GIT", []treeSpec{dir(".GIT", file("added"))}, false},
		{"dir ..", []treeSpec{dir("..", file("added"))}, false},
		{"dir git~1", []treeSpec{dir("git~1", file("added"))}, false},
		{"nested .git", []treeSpec{dir("a", dir(".git", file("added")))}, false},
		{"file ..", []treeSpec{file("..")}, false},
		{"file .git/x", []treeSpec{file(".git/x")}, false},
		{"file a/.git", []treeSpec{dir("a", file(".git"))}, false},
		{"file ../added", []treeSpec{file("../added")}, false},
		{"file /added", []treeSpec{file("/added")}, false},
		{"file .git with a trailing dot", []treeSpec{file(".git.")}, false},
		{"file with an ignored code point", []treeSpec{file(".g\u200cit")}, false},
		{"file with a control character", []treeSpec{file("a\x01b")}, false},
		{"device name", []treeSpec{file("aux")}, false},
		{"symlink .gitmodules", []treeSpec{link(".gitmodules")}, false},
		{"symlink and directory", []treeSpec{link("both"), dir("both", file("added"))}, false},
		{"symlink and slash name", []treeSpec{link("both"), file("both/added")}, false},
	}
	if runtime.GOOS == "darwin" {
		cases = append(cases, caseSpec{"symlink and directory by case", []treeSpec{dir("BOTH", file("added")), link("both")}, false})
	}
	run := func(args ...string) func(*testing.T, string) (bool, string) {
		return func(t *testing.T, repo string) (bool, string) {
			res, err := Exec(t.Context(), repo, args)
			if err != nil {
				return true, err.Error()
			}
			return res.ExitCode != 0, res.Stderr
		}
	}
	library := func(err error) (bool, string) {
		if err != nil {
			return true, err.Error()
		}
		return false, ""
	}
	forms := []struct {
		name            string
		clean, diverged bool
		run             func(*testing.T, string) (refused bool, msg string)
	}{
		{name: "checkout", run: run("checkout", "other")},
		{name: "checkout -f", run: run("checkout", "-f", "other")},
		{name: "checkout detached", run: run("checkout", "other~0")},
		{name: "checkout -b", run: run("checkout", "-b", "x", "other")},
		{name: "checkout -f -b", run: run("checkout", "-f", "-b", "x", "other")},
		{name: "checkout -B", run: run("checkout", "-B", "x", "other")},
		{name: "switch", run: run("switch", "other")},
		{name: "switch -c", run: run("switch", "-c", "x", "other")},
		{name: "library checkout", run: func(_ *testing.T, repo string) (bool, string) {
			_, err := Checkout(CheckoutOptions{RepoPath: repo, Branch: "other"})
			return library(err)
		}},
		{name: "reset --hard", run: run("reset", "--hard", "other")},
		{name: "library reset", run: func(_ *testing.T, repo string) (bool, string) {
			_, err := Reset(ResetOpts{RepoPath: repo, Mode: ResetHard, Commit: "other"})
			return library(err)
		}},
		{name: "merge", run: run("merge", "other")},
		{name: "merge --no-ff", clean: true, run: run("merge", "--no-ff", "other")},
		{name: "merge diverged", clean: true, diverged: true, run: run("merge", "other")},
		{name: "library merge", run: func(_ *testing.T, repo string) (bool, string) {
			_, err := Merge(MergeOptions{RepoPath: repo, Ref: "other"})
			return library(err)
		}},
		{name: "pull", run: run("pull", "origin", "other")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seedTop := t.TempDir()
			seed := filepath.Join(seedTop, "r")
			if err := os.MkdirAll(filepath.Join(seedTop, "outside"), 0o755); err != nil {
				t.Fatal(err)
			}
			hostGit(t, seedTop, "init", "-q", "-b", "main", "r")
			hostGit(t, seed, "config", "user.email", "t@example.com")
			hostGit(t, seed, "config", "user.name", "T")
			write(t, seed, "f", "one\n")
			hostGit(t, seed, "add", "f")
			hostGit(t, seed, "commit", "-qm", "c1")
			entries := append(append([]treeSpec(nil), tc.entries...), treeSpec{mode: "100644", name: "f", data: "one\n"})
			if tc.safe { // in name order, as git writes a tree
				entries[0], entries[1] = entries[1], entries[0]
			}
			tree := writeRawTree(t, seed, entries)
			other := hostGitInput(t, seed, "other", "commit-tree", tree, "-p", "main")
			hostGit(t, seed, "update-ref", "refs/heads/other", other)
			hostGit(t, seed, "remote", "add", "origin", seed)

			for _, form := range forms {
				for _, dirty := range []bool{false, true} {
					if dirty && form.clean {
						continue
					}
					t.Run(fmt.Sprintf("%s dirty=%v", form.name, dirty), func(t *testing.T) {
						top := t.TempDir()
						if err := os.CopyFS(top, os.DirFS(seedTop)); err != nil {
							t.Fatal(err)
						}
						repo := filepath.Join(top, "r")
						if form.diverged {
							write(t, repo, "g", "g\n")
							hostGit(t, repo, "add", "g")
							hostGit(t, repo, "commit", "-qm", "ours")
						}
						if dirty {
							write(t, repo, "f", "one\nmine\n")
						}
						hostGit(t, repo, "status")
						before := wholeState(t, top)
						refused, msg := form.run(t, repo)
						if refused == tc.safe {
							t.Fatalf("refused = %v (%s)", refused, msg)
						}
						if tc.safe {
							if _, err := os.Stat(filepath.Join(repo, "plain", "added")); err != nil {
								t.Fatal(err)
							}
							return
						}
						if !strings.Contains(msg, "invalid path") || !strings.Contains(msg, "Nothing was changed") {
							t.Errorf("message = %q, want it to name the invalid path", msg)
						}
						if after := wholeState(t, top); after != before {
							t.Errorf("changed something:\n--- before\n%s\n--- after\n%s", before, after)
						}
					})
				}
			}
		})
	}
}

// A merge replaces a tracked link and keeps to the tree.
func TestMergeWithSymlinks(t *testing.T) {
	needHostGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	for _, tc := range []struct {
		name         string
		base, target func(t *testing.T, repo string)
		local        func(t *testing.T, repo string)
		refused      bool
	}{
		{name: "tracked link becomes a file",
			base:   func(t *testing.T, d string) { symlinkTo(t, "../outside/kept", filepath.Join(d, "l")) },
			target: func(t *testing.T, d string) { remove(t, d, "l"); write(t, d, "l", "new\n") }},
		{name: "tracked link becomes a directory",
			base:   func(t *testing.T, d string) { symlinkTo(t, "../outside", filepath.Join(d, "l")) },
			target: func(t *testing.T, d string) { remove(t, d, "l"); write(t, d, "l/kept", "new\n") }},
		{name: "directory becomes a link",
			base: func(t *testing.T, d string) { write(t, d, "l/kept", "old\n") },
			target: func(t *testing.T, d string) {
				remove(t, d, "l")
				symlinkTo(t, "../outside", filepath.Join(d, "l"))
			}},
		{name: "ignored link where a directory goes",
			base:    func(t *testing.T, d string) { write(t, d, ".gitignore", "/l\n") },
			target:  func(t *testing.T, d string) { write(t, d, "l/kept", "new\n"); hostGit(t, d, "add", "-f", "l/kept") },
			local:   func(t *testing.T, d string) { symlinkTo(t, "../outside", filepath.Join(d, "l")) },
			refused: true},
	} {
		for _, kind := range []string{"clean", "dirty", "diverged"} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				top := t.TempDir()
				repo := filepath.Join(top, "r")
				write(t, top, "outside/kept", "mine\n")
				hostGit(t, top, "init", "-q", "-b", "main", "r")
				hostGit(t, repo, "config", "user.email", "t@example.com")
				hostGit(t, repo, "config", "user.name", "T")
				write(t, repo, "f", "one\n")
				tc.base(t, repo)
				hostGit(t, repo, "add", "-A")
				hostGit(t, repo, "commit", "-qm", "c1")
				hostGit(t, repo, "checkout", "-q", "-b", "next")
				tc.target(t, repo)
				hostGit(t, repo, "add", "-A")
				hostGit(t, repo, "commit", "-qm", "c2")
				hostGit(t, repo, "checkout", "-q", "main")
				switch kind {
				case "dirty":
					write(t, repo, "f", "one\nmine\n")
				case "diverged":
					write(t, repo, "g", "g\n")
					hostGit(t, repo, "add", "g")
					hostGit(t, repo, "commit", "-qm", "ours")
				}
				if tc.local != nil {
					tc.local(t, repo)
				}
				before := wholeState(t, top)
				_, err := Merge(MergeOptions{RepoPath: repo, Ref: "next"})
				if (err != nil) != tc.refused {
					t.Fatalf("err = %v, want refused = %v", err, tc.refused)
				}
				if data, err := os.ReadFile(filepath.Join(top, "outside", "kept")); err != nil || string(data) != "mine\n" {
					t.Errorf("the file outside changed: %q, %v", data, err)
				}
				if tc.refused {
					if after := wholeState(t, top); after != before {
						t.Errorf("refused but changed something:\n--- before\n%s\n--- after\n%s", before, after)
					}
					return
				}
				if got := hostGit(t, repo, "diff", "next", "--", "l"); got != "" {
					t.Errorf("l differs from the merged commit:\n%s", got)
				}
			})
		}
	}
}

func symlinkTo(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}
