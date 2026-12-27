package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/format/index"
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

func TestUpdateIndexFileDirectoryReplacement(t *testing.T) {
	for _, reverse := range []bool{true, false} {
		for _, cacheInfo := range []bool{true, false} {
			d := prepareReplacement(t, "b", reverse, false)
			name := "b/x"
			if reverse {
				name = "b"
			}
			args := []string{"update-index", "--add"}
			if cacheInfo {
				hash := strings.TrimSpace(hostGit(t, d, "hash-object", "-w", name))
				args = append(args, "--cacheinfo", "100644", hash)
			}
			args = append(args, name)
			r, err := Exec(context.Background(), d, args)
			if err != nil || r.ExitCode != 0 {
				t.Fatalf("%v: %+v %v", args, r, err)
			}
			names := strings.Fields(hostGit(t, d, "ls-files"))
			if len(names) != 3 || !slices.Contains(names, name) || !slices.Contains(names, "b-c") || !slices.Contains(names, "b.txt") {
				t.Fatalf("%v: %v", args, names)
			}
			hostGit(t, d, "write-tree")
			hostGit(t, d, "fsck", "--no-dangling")
		}
	}
}
