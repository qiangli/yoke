package git

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

type indexReadCounter struct {
	billy.Filesystem
	reads int
}

func (fs *indexReadCounter) Open(name string) (billy.File, error) {
	if name == "index" || name == "index.lock" {
		fs.reads++
	}
	return fs.Filesystem.Open(name)
}
func TestStage200Paths(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"base": "base"})
	fs := &indexReadCounter{Filesystem: osfs.New(filepath.Join(d, ".git"))}
	store := filesystem.NewStorage(fs, cache.NewObjectLRUDefault())
	repo, err := gogit.Open(store, osfs.New(d))
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		name := fmt.Sprintf("file%03d", i)
		write(t, d, name, name)
	}
	release, err := store.BeginIndexLock()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r, err := addToIndex(repo, wt, d, []string{"-A"})
	if err != nil || r.ExitCode != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if err := store.PublishIndex(); err != nil {
		t.Fatal(err)
	}
	if fs.reads != 1 {
		t.Fatalf("read the index %d times", fs.reads)
	}
	if got := len(strings.Fields(hostGit(t, d, "ls-files"))); got != 201 {
		t.Fatalf("indexed %d paths", got)
	}
}

func nestedFileContents(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(root, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(name)
		if err == nil {
			files[name] = string(data)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestLegacyNestedRecovery(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "T")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "T")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	for _, committed := range []bool{false, true} {
		d := initSimpleRepo(t, map[string]string{"a": "base"})
		hostGit(t, d, "clone", "-q", ".", "sub dir")
		hash := strings.TrimSpace(hostGit(t, d, "rev-parse", "HEAD:a"))
		hostGit(t, d, "update-index", "--add", "--cacheinfo", "100644", hash, "sub dir/a")
		if committed {
			hostGit(t, d, "-c", "user.name=T", "-c", "user.email=t@t", "commit", "-qm", "legacy")
		}
		write(t, d, "a", "edited")
		sub := filepath.Join(d, "sub dir")
		before := nestedFileContents(t, sub)
		var recovery []string
		for _, args := range [][]string{{"status"}, {"diff"}, {"diff", "HEAD"}, {"add", "-A"}, {"commit", "-am", "edit"}, {"stash"}, {"reset", "--hard"}} {
			r, err := Exec(context.Background(), d, args)
			if err != nil || r.ExitCode == 0 || !strings.HasSuffix(r.Stderr, "run: git rm -r --cached 'sub dir'\n") {
				t.Fatalf("committed=%v %v: %+v %v", committed, args, r, err)
			}
			advice := strings.Split(strings.TrimSpace(r.Stderr), "\n")
			recovery = strings.Fields(strings.TrimPrefix(advice[len(advice)-1], "run: git "))
			recovery = append(recovery[:3], strings.Trim(strings.Join(recovery[3:], " "), "'"))
		}
		r, err := Exec(context.Background(), d, recovery)
		if err != nil || r.ExitCode != 0 || hostGit(t, d, "ls-files", "sub dir") != "" {
			t.Fatalf("recovery %+v %v", r, err)
		}
		for _, args := range [][]string{{"status"}, {"diff"}, {"diff", "HEAD"}, {"add", "-A"}, {"commit", "-am", "edit"}, {"stash"}, {"reset", "--hard"}} {
			r, err := Exec(context.Background(), d, args)
			if err != nil || r.ExitCode != 0 {
				t.Fatalf("after recovery committed=%v %v: %+v %v", committed, args, r, err)
			}
		}
		if !maps.Equal(before, nestedFileContents(t, sub)) {
			t.Fatal("nested checkout changed during recovery")
		}
	}
}

func TestStagingPreservesConcurrentIndexReplacement(t *testing.T) {
	d := initSimpleRepo(t, map[string]string{"a": "before"})
	r, err := openRepo(d)
	if err != nil {
		t.Fatal(err)
	}
	w, err := r.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	write(t, d, "a", "after")
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { unlock(false, &err) }()
	res, err := addToIndex(r, w, d, []string{"-u"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	name := filepath.Join(d, ".git", "index")
	original, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name+".other", original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(name+".other", name); err != nil {
		t.Fatal(err)
	}
	if err := r.Storer.(*filesystem.Storage).PublishIndex(); err == nil {
		t.Fatal("overwrote concurrent index")
	}
	if got, err := os.ReadFile(name); err != nil || !bytes.Equal(got, original) {
		t.Fatalf("replacement index changed: %v", err)
	}
}
