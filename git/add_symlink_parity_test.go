package git

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAddSymlinkRepresentationMatchesHostGit(t *testing.T) {
	for _, operation := range []string{"exec", "typed", "all"} {
		t.Run(operation, func(t *testing.T) {
			needHostGit(t)
			dir := t.TempDir()
			hostGit(t, dir, "init", "-q")
			write(t, dir, "link", "original")
			hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
			hostGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",link")
			hostGit(t, dir, "config", "core.symlinks", "false")
			write(t, dir, "link", "replacement\\target\n")
			if err := os.Chmod(filepath.Join(dir, "link"), 0755); err != nil {
				t.Fatal(err)
			}
			index := filepath.Join(dir, ".git", "index")
			before, err := os.ReadFile(index)
			if err != nil {
				t.Fatal(err)
			}
			hostGit(t, dir, "add", "link")
			want := hostGit(t, dir, "ls-files", "-s", "link")
			if err := os.WriteFile(index, before, 0644); err != nil {
				t.Fatal(err)
			}
			switch operation {
			case "exec":
				res, err := Exec(context.Background(), dir, []string{"add", "link"})
				if err != nil || res.ExitCode != 0 {
					t.Fatalf("add: %+v %v", res, err)
				}
			case "typed":
				if _, err := Add(AddOptions{RepoPath: dir, Path: "link"}); err != nil {
					t.Fatal(err)
				}
			case "all":
				if _, err := Add(AddOptions{RepoPath: dir, All: true}); err != nil {
					t.Fatal(err)
				}
			}
			if got := hostGit(t, dir, "ls-files", "-s", "link"); got != want {
				t.Errorf("got %s want %s", got, want)
			}
		})
	}
}

func TestAddLiteralBackslashSymlinkMatchesHostGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("backslash is a separator on Windows")
	}
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	replaceWithSymlink(t, filepath.Join(dir, "link"), `..\f`)
	hostGit(t, dir, "add", "link")
	want := hostGit(t, dir, "ls-files", "-s", "link")
	hostGit(t, dir, "rm", "--cached", "-q", "link")
	if _, err := Add(AddOptions{RepoPath: dir, Path: "link"}); err != nil {
		t.Fatal(err)
	}
	if got := hostGit(t, dir, "ls-files", "-s", "link"); got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestCommitAllSymlinkRepresentationMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "core.symlinks", "true")
	replaceWithSymlink(t, filepath.Join(dir, "link"), "original")
	hostGit(t, dir, "add", "link")
	hostGit(t, dir, "commit", "-qm", "initial")
	hostGit(t, dir, "config", "core.symlinks", "false")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "link", "replacement\n")
	if _, err := Commit(CommitOptions{RepoPath: dir, Message: "all", All: true, AuthorName: "t", AuthorEmail: "t@t"}); err != nil {
		t.Fatal(err)
	}
	got := hostGit(t, dir, "ls-tree", "HEAD", "link")
	hostGit(t, dir, "reset", "--soft", "HEAD^")
	hostGit(t, dir, "reset", "-q")
	hostGit(t, dir, "commit", "-qam", "all")
	want := hostGit(t, dir, "ls-tree", "HEAD", "link")
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestStashSymlinkRepresentationMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "core.symlinks", "true")
	replaceWithSymlink(t, filepath.Join(dir, "link"), "original")
	hostGit(t, dir, "add", "link")
	hostGit(t, dir, "commit", "-qm", "initial")
	hostGit(t, dir, "config", "core.symlinks", "false")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "link", "replacement\n")
	hostGit(t, dir, "stash", "push", "-q")
	want := hostGit(t, dir, "ls-tree", "stash", "link")
	write(t, dir, "link", "replacement\n")
	res, err := Exec(context.Background(), dir, []string{"stash", "push"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("stash: %+v %v", res, err)
	}
	got := hostGit(t, dir, "ls-tree", "stash", "link")
	info, statErr := os.Lstat(filepath.Join(dir, "link"))
	if statErr != nil || !info.Mode().IsRegular() {
		t.Errorf("stash checkout: mode %v, error %v", info, statErr)
	}
	if got != want {
		t.Errorf("got %s want %s", got, want)
	}
}

func TestCheckoutSymlinkRepresentationMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "core.symlinks", "true")
	replaceWithSymlink(t, filepath.Join(dir, "link"), "original")
	hostGit(t, dir, "add", "link")
	hostGit(t, dir, "commit", "-qm", "initial")
	hostGit(t, dir, "config", "core.symlinks", "false")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(context.Background(), dir, []string{"checkout", "--", "link"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("checkout: %+v %v", res, err)
	}
	info, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("checkout mode %v, want regular file", info.Mode())
	}
	data, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil || string(data) != "original" {
		t.Fatalf("checkout content %q: %v", data, err)
	}
}

func TestBranchCheckoutSymlinkRepresentationMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "file", "file")
	hostGit(t, dir, "add", "file")
	hostGit(t, dir, "commit", "-qm", "initial")
	hostGit(t, dir, "checkout", "-qb", "linkbranch")
	write(t, dir, "link", "original")
	hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
	hostGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",link")
	hostGit(t, dir, "commit", "-qm", "link")
	hostGit(t, dir, "config", "core.symlinks", "false")
	hostGit(t, dir, "checkout", "-q", "main")
	res, err := Exec(context.Background(), dir, []string{"checkout", "linkbranch"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("checkout: %+v %v", res, err)
	}
	info, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("checkout mode %v, want regular file", info.Mode())
	}
	data, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil || string(data) != "original" {
		t.Fatalf("checkout content %q: %v", data, err)
	}
}
