package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/filemode"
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

func TestDisabledSymlinkStatusAndResetMatchesHostGit(t *testing.T) {
	for _, value := range []string{"false", "no"} {
		t.Run(value, func(t *testing.T) {
			needHostGit(t)
			dir := t.TempDir()
			hostGit(t, dir, "init", "-q")
			write(t, dir, "link", "target\n")
			hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
			hostGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",link")
			hostGit(t, dir, "commit", "-qm", "link")
			hostGit(t, dir, "config", "core.symlinks", value)
			hostGit(t, dir, "reset", "--hard", "-q")
			for _, args := range [][]string{{"status", "--porcelain"}, {"diff-files", "--name-only"}} {
				want := hostGit(t, dir, args...)
				res, err := Exec(context.Background(), dir, args)
				if err != nil || res.ExitCode != 0 || res.Stdout != want {
					t.Errorf("%v: got %+v %v want %q", args, res, err, want)
				}
			}
			if err := os.Remove(filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			res, err := Exec(context.Background(), dir, []string{"reset", "--hard"})
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("reset: %+v %v", res, err)
			}
			fi, err := os.Lstat(filepath.Join(dir, "link"))
			if err != nil || !fi.Mode().IsRegular() {
				t.Errorf("reset mode %v: %v", fi, err)
			}
		})
	}
}

func TestDisabledSymlinkChmodMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	write(t, dir, "link", "target")
	hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
	hostGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",link")
	hostGit(t, dir, "config", "core.symlinks", "false")
	index := filepath.Join(dir, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "update-index", "--chmod=+x", "link")
	cmd.Dir = dir
	if err := cmd.Run(); err == nil {
		t.Fatal("host chmod unexpectedly succeeded")
	}
	want := hostGit(t, dir, "ls-files", "-s", "link")
	if err := os.WriteFile(index, before, 0644); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(context.Background(), dir, []string{"update-index", "--chmod=+x", "link"})
	if err != nil || res.ExitCode != 128 {
		t.Fatalf("chmod: %+v %v", res, err)
	}
	if got := hostGit(t, dir, "ls-files", "-s", "link"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestDisabledSymlinkForceCheckoutMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "link", "target")
	hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
	hostGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",link")
	hostGit(t, dir, "commit", "-qm", "link")
	hostGit(t, dir, "config", "core.symlinks", "false")
	hostGit(t, dir, "checkout", "-q", "-b", "other")
	hostGit(t, dir, "checkout", "-q", "-f", "main")
	want, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("host mode: %v %v", fi, err)
	}
	hostGit(t, dir, "checkout", "-q", "other")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(context.Background(), dir, []string{"checkout", "-f", "main"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("checkout: %+v %v", res, err)
	}
	fi, err = os.Lstat(filepath.Join(dir, "link"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("mode: %v %v", fi, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "link"))
	if err != nil || string(got) != string(want) {
		t.Fatalf("content %q: %v want %q", got, err, want)
	}
}

func TestFinishAddDoesNotChangeAbsentLinkMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	write(t, dir, "link", "target")
	hash := strings.TrimSpace(hostGit(t, dir, "hash-object", "-w", "link"))
	hostGit(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+hash+",link")
	hostGit(t, dir, "config", "core.symlinks", "false")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "other", "other")
	hostGit(t, dir, "add", "other")
	want := hostGit(t, dir, "ls-files", "-s", "link")
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := indexSnapshot(repo)
	modes := indexModes(repo)
	modes["link"] = filemode.Symlink
	if err := finishAdd(repo, dir, before, modes); err != nil {
		t.Fatal(err)
	}
	if got := hostGit(t, dir, "ls-files", "-s", "link"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestDisabledSymlinkApplyMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "core.symlinks", "false")
	patch := "diff --git a/link b/link\nnew file mode 120000\n--- /dev/null\n+++ b/link\n@@ -0,0 +1 @@\n+target\n\\ No newline at end of file\n"
	write(t, dir, "change.patch", patch)
	hostGit(t, dir, "apply", "--index", "change.patch")
	want := hostGit(t, dir, "ls-files", "-s", "link")
	fi, err := os.Lstat(filepath.Join(dir, "link"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("host mode %v: %v", fi, err)
	}
	hostGit(t, dir, "rm", "-q", "--cached", "link")
	if err := os.Remove(filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(WithCommandInput(context.Background(), strings.NewReader(patch)), dir, []string{"apply", "--index", "-"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("apply: %+v %v", res, err)
	}
	fi, err = os.Lstat(filepath.Join(dir, "link"))
	if err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("mode %v: %v", fi, err)
	}
	if got := hostGit(t, dir, "ls-files", "-s", "link"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}
