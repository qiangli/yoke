package git

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/memory"
)

func TestFileDirectoryReplacement(t *testing.T) {
	for _, key := range []string{"GIT_AUTHOR_DATE", "GIT_COMMITTER_DATE"} {
		t.Setenv(key, "2026-01-01T00:00:00Z")
	}
	for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(key, "t")
	}
	for _, key := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(key, "t@t")
	}
	for _, base := range []string{"b", "a/b"} {
		for _, reverse := range []bool{false, true} {
			for _, link := range []bool{false, true} {
				leaf := base + "/x"
				named := leaf
				if reverse {
					named = base
				}
				move := []string{"mv", base + "-c", leaf + "-moved"}
				if reverse {
					move = []string{"mv", "-f", base + "-c", base}
				}
				for _, args := range [][]string{{"add", "-A"}, {"add", "."}, {"add", "-u"}, {"add", named}, {"commit", "-qam", "edit"}, {"commit", "-qm", "edit", "--", base}, {"stash"}, move, {"rm", "--cached", "-r", base}, {"reset", "--", base}, {"checkout", "."}} {
					t.Run(fmt.Sprintf("%s/reverse=%t/link=%t/%s", base, reverse, link, strings.Join(args, "_")), func(t *testing.T) {
						compareReplacement(t, base, reverse, link, args)
					})
				}
			}
		}
	}
}

func prepareReplacement(t *testing.T, base string, reverse, link bool) string {
	t.Helper()
	leaf := base + "/x"
	d := initSimpleRepo(t, map[string]string{base + "-c": "keep", base + ".txt": "keep"})
	p := filepath.Join(d, base)
	makeFile := func() {
		var err error
		if link {
			err = os.Symlink("absent", p)
		} else {
			err = os.WriteFile(p, []byte("file"), 0644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	makeDir := func() {
		if err := os.Mkdir(p, 0755); err != nil {
			t.Fatal(err)
		}
		write(t, d, leaf, "leaf")
	}
	if reverse {
		makeDir()
	} else {
		makeFile()
	}
	hostGit(t, d, "add", ".")
	hostGit(t, d, "commit", "-qm", "initial")
	if err := os.RemoveAll(p); err != nil {
		t.Fatal(err)
	}
	if reverse {
		makeFile()
	} else {
		makeDir()
	}
	return d
}

func compareReplacement(t *testing.T, base string, reverse, link bool, args []string) {
	t.Helper()
	var states []string
	for _, native := range []bool{false, true} {
		d := prepareReplacement(t, base, reverse, link)
		var rc int
		if native {
			before := replacementState(t, d)
			r, err := Exec(context.Background(), d, args)
			if err != nil {
				// Restoring over another file type can require removing untracked
				// contents. These operations currently refuse before changing the checkout.
				if (args[0] == "stash" || args[0] == "checkout") && (strings.Contains(err.Error(), "cannot restore") || errors.Is(err, syscall.ENOTDIR) || link && errors.Is(err, ErrUnsupported)) {
					if after := replacementState(t, d); before != after {
						t.Fatalf("refusal changed checkout: %s", after)
					}
					t.Logf("git rc/state: %s; native refusal: %v", states[0], err)
					return
				}
				t.Fatal(err)
			}
			rc = r.ExitCode
		} else {
			_, _, rc = hostGitCode(t, d, args...)
		}
		states = append(states, fmt.Sprintf("%d\n%s", rc, replacementState(t, d)))
	}
	if states[0] != states[1] {
		t.Fatalf("git:\n%sbashy:\n%s", states[0], states[1])
	}
}

func replacementState(t *testing.T, d string) string {
	var state strings.Builder
	for _, cmd := range [][]string{{"ls-files", "-s"}, {"status", "--porcelain"}, {"ls-tree", "-r", "HEAD"}, {"fsck", "--no-dangling"}} {
		out, stderr, code := hostGitCode(t, d, cmd...)
		fmt.Fprintln(&state, code, out, stderr)
	}
	return state.String()
}

func TestTreeRejectsFileDirectoryConflict(t *testing.T) {
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	for _, parentFirst := range []bool{true, false} {
		d := initSimpleRepo(t, map[string]string{"b": "content", "b-c": "neighbor"})
		repo, err := openRepo(d)
		if err != nil {
			t.Fatal(err)
		}
		idx, err := repo.Storer.Index()
		if err != nil {
			t.Fatal(err)
		}
		child := *idx.Entries[0]
		child.Name = "b/x"
		if parentFirst {
			idx.Entries = append(idx.Entries, &child)
		} else {
			idx.Entries = append([]*index.Entry{&child}, idx.Entries...)
		}
		if err := idx.CheckTreePaths(); err != index.PathConflictError("b") {
			t.Fatalf("parentFirst=%t: %v", parentFirst, err)
		}
		if err := repo.Storer.SetIndex(idx); err != nil {
			t.Fatal(err)
		}
		head := hostGit(t, d, "rev-parse", "HEAD")
		for _, args := range [][]string{{"write-tree"}, {"commit", "-qm", "broken"}} {
			r, err := Exec(context.Background(), d, args)
			if err != nil || r.ExitCode != 128 || !strings.Contains(r.Stderr, `"b" is both a file and a directory`) {
				t.Fatalf("%v: %+v %v", args, r, err)
			}
			if hostGit(t, d, "rev-parse", "HEAD") != head {
				t.Fatal("invalid tree moved HEAD")
			}
		}
	}
}

func TestIndexCollisionPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, layout string
		args         []string
	}{
		{"parent", "file", []string{"update-index", "--add", "--cacheinfo", "100644,H,b/x"}},
		{"children", "dir", []string{"update-index", "--add", "--cacheinfo", "100644,H,b"}},
		{"worktree", "file", []string{"update-index", "--add", "b/x"}},
		{"worktree-children", "dir", []string{"update-index", "--add", "b"}},
		{"mv-source", "file", []string{"mv", "b", "q"}},
		{"unmerged-descendants", "conflict-dir", []string{"add", "b"}},
		{"unmerged", "conflict", []string{"add", "b/x"}},
		{"link-add", "link", []string{"add", "b/x"}},
		{"link-commit", "link", []string{"commit", "-m", "x", "--", "b/x"}},
		{"link-update", "link", []string{"update-index", "--add", "b/x"}},
		{"link-cache", "link", []string{"update-index", "--add", "--cacheinfo", "100644,H,b/x"}},
		{"link-mv", "link", []string{"mv", "b-c", "b/x2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := prepareReplacement(t, "b", tc.layout == "dir" || tc.layout == "conflict-dir", false)
			h := strings.TrimSpace(hostGit(t, d, "rev-parse", "HEAD:b-c"))
			if tc.layout == "link" {
				hostGit(t, d, "update-index", "--cacheinfo", "160000,"+strings.TrimSpace(hostGit(t, d, "rev-parse", "HEAD"))+",b")
			}
			if strings.HasPrefix(tc.layout, "conflict") {
				repo, err := openRepo(d)
				if err != nil {
					t.Fatal(err)
				}
				idx, err := repo.Storer.Index()
				if err != nil {
					t.Fatal(err)
				}
				name := "b"
				if tc.layout == "conflict-dir" {
					name = "b/x"
				}
				e, err := idx.Entry(name)
				if err != nil {
					t.Fatal(err)
				}
				e.Stage = 2
				theirs := *e
				theirs.Stage = 3
				idx.Entries = append(idx.Entries, &theirs)
				if err := repo.Storer.SetIndex(idx); err != nil {
					t.Fatal(err)
				}
			}
			args := slices.Clone(tc.args)
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], "H", h)
			}
			before := hostGit(t, d, "ls-files", "-s")
			indexFile := filepath.Join(d, ".git", "index")
			original, err := os.ReadFile(indexFile)
			if err != nil {
				t.Fatal(err)
			}
			r, err := Exec(context.Background(), d, args)
			if err != nil {
				t.Fatal(err)
			}
			after := hostGit(t, d, "ls-files", "-s")
			if strings.HasPrefix(tc.layout, "conflict") {
				if err := os.WriteFile(indexFile, original, 0644); err != nil {
					t.Fatal(err)
				}
				hostGit(t, d, args...)
				if r.ExitCode != 0 || after != hostGit(t, d, "ls-files", "-s") {
					t.Fatalf("%+v index %s", r, after)
				}
				return
			}
			if r.ExitCode != 128 || after != before {
				t.Fatalf("%+v index %s", r, after)
			}
			if tc.layout == "link" && !strings.Contains(r.Stderr, "is in submodule 'b'") {
				t.Fatal(r.Stderr)
			}
			_, _, rc := hostGitCode(t, d, args...)
			// Git permits mv into an empty gitlink checkout. Our explicit submodule policy refuses it.
			if (rc == 0) != (tc.name == "link-mv") {
				t.Fatalf("unexpected git rc %d", rc)
			}
		})
	}
}

func TestDuplicateHeadRecovery(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"b/x": "content"})
	raw := []byte{}
	for _, entry := range []struct{ mode, rev string }{{"100644", "HEAD:b/x"}, {"40000", "HEAD:b"}} {
		hash, err := hex.DecodeString(strings.TrimSpace(hostGit(t, d, "rev-parse", entry.rev)))
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, entry.mode+" b\x00"...)
		raw = append(raw, hash...)
	}
	file := filepath.Join(t.TempDir(), "tree")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	tree := strings.TrimSpace(hostGit(t, d, "hash-object", "--literally", "-w", "-t", "tree", file))
	commit := strings.TrimSpace(hostGit(t, d, "commit-tree", tree, "-p", "HEAD", "-m", "duplicate"))
	hostGit(t, d, "update-ref", "HEAD", commit)
	for _, args := range [][]string{{"status"}, {"add", "-A"}, {"commit", "-m", "repair"}} {
		r, err := Exec(context.Background(), d, args)
		if err != nil || r.ExitCode != 128 || !strings.Contains(r.Stderr, "/usr/bin/git add -A") || !strings.Contains(r.Stderr, "/usr/bin/git commit -m") {
			t.Fatalf("%v: %+v %v", args, r, err)
		}
	}
	hostGit(t, d, "add", "-A")
	hostGit(t, d, "commit", "-m", "Repair duplicate tree entries")
	if got := hostGit(t, d, "ls-tree", "-r", "--name-only", "HEAD"); got != "b/x\n" {
		t.Fatal(got)
	}
	if r, err := Exec(context.Background(), d, []string{"status", "--porcelain"}); err != nil || r.ExitCode != 0 || r.Stdout != "" {
		t.Fatalf("after repair: %+v %v", r, err)
	}
}

func TestIndexReplacementCallers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		obstruct bool
	}{
		{"read-tree", []string{"read-tree", "next"}, false},
		{"prefix-exact", []string{"read-tree", "--prefix=b/", "next:b"}, false},
		{"prefix-overlap", []string{"read-tree", "--prefix=b/", "next"}, false},
		{"restore-staged", []string{"restore", "--source=next", "--staged", "--", "b"}, false},
		{"merge", []string{"merge", "--ff-only", "next"}, false},
		{"merge-obstruction", []string{"merge", "--ff-only", "next"}, true},
		{"checkout", []string{"checkout", "next"}, false},
		{"checkout-obstruction", []string{"checkout", "next"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := prepareReplacement(t, "b", false, false)
			hostGit(t, d, "checkout", "-qb", "next")
			hostGit(t, d, "add", "-A")
			hostGit(t, d, "commit", "-qm", "nested")
			hostGit(t, d, "checkout", "-q", "-")
			if tc.name == "prefix-exact" {
				hostGit(t, d, "read-tree", "next")
			}
			if tc.obstruct {
				write(t, d, "b", "local edit")
			}
			before := replacementState(t, d)
			_, _, gitRC := hostGitCode(t, d, tc.args...)
			want := replacementState(t, d)
			hostGit(t, d, "checkout", "-q", "main")
			hostGit(t, d, "reset", "--hard", "next^")
			if tc.name == "prefix-exact" {
				hostGit(t, d, "read-tree", "next")
			}
			if tc.obstruct {
				write(t, d, "b", "local edit")
			}
			r, err := Exec(context.Background(), d, tc.args)
			if err != nil {
				if (gitRC != 0 || strings.HasPrefix(tc.name, "prefix-") && errors.Is(err, ErrUnsupported)) && replacementState(t, d) == before {
					return
				}
				t.Fatal(err)
			}
			if (r.ExitCode == 0) != (gitRC == 0) || replacementState(t, d) != want {
				t.Fatalf("git rc %d, native %+v\ngit %s\nnative %s", gitRC, r, want, replacementState(t, d))
			}
		})
	}
}

func TestCheckoutKeepsMissingStagedDescendant(t *testing.T) {
	for _, verb := range []string{"checkout", "merge"} {
		t.Run(verb, func(t *testing.T) {
			d := initSimpleRepo(t, map[string]string{"base": "base"})
			hostGit(t, d, "checkout", "-qb", "next")
			write(t, d, "b", "target")
			hostGit(t, d, "add", "b")
			hostGit(t, d, "commit", "-qm", "target")
			stage := func() {
				hostGit(t, d, "checkout", "-q", "main")
				hostGit(t, d, "reset", "--hard", "next^")
				if err := os.Mkdir(filepath.Join(d, "b"), 0755); err != nil {
					t.Fatal(err)
				}
				write(t, d, "b/x", "staged only")
				hostGit(t, d, "add", "b/x")
				if err := os.RemoveAll(filepath.Join(d, "b")); err != nil {
					t.Fatal(err)
				}
			}
			stage()
			hostGit(t, d, verb, "next")
			want := replacementState(t, d)
			// Clear the staged test fixture before switching back to the base.
			hostGit(t, d, "reset", "--hard", "HEAD")
			stage()
			r, err := Exec(context.Background(), d, []string{verb, "next"})
			if err != nil || r.ExitCode != 0 || replacementState(t, d) != want {
				t.Fatalf("%+v %v\n%s", r, err, replacementState(t, d))
			}
		})
	}
}

// Both storage backends publish through ResolveInsertions. The porcelain
// tests cover the filesystem backend, including the host Git comparison.
func TestMemoryIndexCollisionStages(t *testing.T) {
	idx := &index.Index{}
	for _, stage := range []index.Stage{2, 3} {
		idx.Entries = append(idx.Entries, &index.Entry{Name: "b", Stage: stage})
	}
	idx.Entries = append(idx.Entries, &index.Entry{Name: "d/x"})
	idx.Add("b/x")
	idx.Add("d")
	store := memory.NewStorage()
	if err := store.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	got, err := store.Index()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range got.Entries {
		names = append(names, fmt.Sprintf("%s:%d", e.Name, e.Stage))
	}
	if !slices.Equal(names, []string{"b:2", "b:3", "b/x:0", "d:0"}) {
		t.Fatal(names)
	}
}
