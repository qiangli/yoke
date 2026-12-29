package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAlternateIndexTransactions(t *testing.T) {
	dir := round5Repo(t)
	base := round5Run(t, dir, "write-tree").Stdout
	alt := filepath.Join(t.TempDir(), "index")
	t.Setenv("GIT_INDEX_FILE", alt)
	round5Run(t, dir, "read-tree", "--empty")
	if got := round5Run(t, dir, "ls-files").Stdout; got != "" {
		t.Fatal(got)
	}
	round5Run(t, dir, "read-tree", "HEAD")
	if got := round5Run(t, dir, "write-tree").Stdout; got != base {
		t.Fatal(got, base)
	}
	if got := round5Run(t, dir, "cat-file", "blob", "HEAD:hello.txt").Stdout; got != "hello\n" {
		t.Fatal(got)
	}
	round5Run(t, dir, "read-tree", "--prefix=copy/", "HEAD")
	if got := round5Run(t, dir, "ls-files", "copy/hello.txt").Stdout; got != "copy/hello.txt\n" {
		t.Fatal(got)
	}
	round5Run(t, dir, "read-tree", "HEAD")
	hash := strings.TrimSpace(round5Run(t, dir, "hash-object", "-w", "hello.txt").Stdout)
	round5Run(t, dir, "update-index", "--add", "--cacheinfo", "100644,"+hash+",one")
	round5Run(t, dir, "update-index", "--add", "--cacheinfo", "100644", hash, "two")
	if got := round5Run(t, dir, "diff", "--cached", "--name-only").Stdout; got != "one\ntwo\n" {
		t.Fatal(got)
	}
	if path := round5Run(t, dir, "rev-parse", "--git-path", "index").Stdout; path != alt+"\n" {
		t.Fatal(path)
	}
	t.Setenv("GIT_INDEX_FILE", "")
	if got := round5Run(t, dir, "write-tree").Stdout; got != base {
		t.Fatal(got, base)
	}
}
func TestAlternateIndexLockAcrossProcesses(t *testing.T) {
	if dir := os.Getenv("TEST_CHILD_INDEX_DIR"); dir != "" {
		res, err := Exec(context.Background(), dir, []string{"read-tree", "--empty"})
		if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "File exists") {
			t.Fatal(res, err)
		}
		return
	}
	dir := round5Repo(t)
	alt := filepath.Join(t.TempDir(), "index")
	t.Setenv("GIT_INDEX_FILE", alt)
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock(false, &err)
	child := exec.Command(os.Args[0], "-test.run=^TestAlternateIndexLockAcrossProcesses$")
	child.Env = append(os.Environ(), "TEST_CHILD_INDEX_DIR="+dir)
	if out, e := child.CombinedOutput(); e != nil {
		t.Fatalf("%v %s", e, out)
	}
}
func TestGitPathFromSubdirectory(t *testing.T) {
	dir := round5Repo(t)
	for _, tc := range []struct {
		args []string
		want string
	}{{[]string{"--git-common-dir"}, "../.git"}, {[]string{"--git-path", "index"}, "../.git/index"}} {
		if got := round5Run(t, filepath.Join(dir, "d"), append([]string{"rev-parse"}, tc.args...)...).Stdout; got != tc.want+"\n" {
			t.Fatal(got)
		}
	}
}

// core.hooksPath decides where hooks are; every other path stays in .git.
func TestGitPathHooksMatchesHost(t *testing.T) {
	host, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no host git")
	}
	dir := round5Repo(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, value := range []string{"unset", ".git/custom-hooks", "my/hooks", "../out", "~/h", filepath.ToSlash(home) + "/all"} {
		if value != "unset" {
			if err := exec.Command(host, "-C", dir, "config", "core.hooksPath", value).Run(); err != nil {
				t.Fatal(err)
			}
		}
		for _, at := range []string{".", "d"} {
			for _, args := range [][]string{{"--git-path", "hooks"}, {"--git-path", "hooks/abc"}, {"--git-path", "hooksx"}, {"--path-format=absolute", "--git-path", "hooks"}} {
				args = append([]string{"rev-parse"}, args...)
				cmd := exec.Command(host, args...)
				cmd.Dir = filepath.Join(dir, at)
				want, err := cmd.Output()
				if err != nil {
					t.Fatal(err)
				}
				if got := round5Run(t, cmd.Dir, args...).Stdout; got != string(want) {
					t.Errorf("%s, in %s: %v = %q, want %q", value, at, args, got, want)
				}
			}
		}
	}
	ctx := WithConfigOverrides(context.Background(), map[string]string{"core.hookspath": "once"})
	if got, err := Exec(ctx, dir, []string{"rev-parse", "--git-path", "hooks/a"}); err != nil || got.Stdout != "once/a\n" {
		t.Errorf("with -c: %+v, %v", got, err)
	}
}

func TestHashObjectInput(t *testing.T) {
	dir := round5Repo(t)
	ctx := WithCommandInput(context.Background(), strings.NewReader("hello\n"))
	res, err := Exec(ctx, dir, []string{"hash-object", "-w", "--stdin"})
	if err != nil || res.Stdout != round5Run(t, dir, "hash-object", "hello.txt").Stdout {
		t.Fatal(res, err)
	}
}
func TestDetachedWorktreesSharingBasename(t *testing.T) {
	dir := round5Repo(t)
	a := filepath.Join(t.TempDir(), "wt")
	b := filepath.Join(t.TempDir(), "wt")
	ch := make(chan error, 2)
	for _, dst := range []string{a, b} {
		go func() {
			r, e := Exec(context.Background(), dir, []string{"worktree", "add", "-q", "--detach", dst, "HEAD"})
			if e == nil && r.ExitCode != 0 {
				e = errors.New(r.Stderr)
			}
			ch <- e
		}()
	}
	for range 2 {
		if e := <-ch; e != nil {
			t.Fatal(e)
		}
	}
	if err := os.RemoveAll(a); err != nil {
		t.Fatal(err)
	}
	round5Run(t, dir, "worktree", "prune")
	admins, err := worktreeAdmins(filepath.Join(dir, ".git"))
	if err != nil || len(admins) != 1 {
		t.Fatal(admins, err)
	}
	if got := round5Run(t, b, "rev-parse", "--git-common-dir").Stdout; got != filepath.Join(dir, ".git")+"\n" {
		t.Fatal(got)
	}
}
func TestDiffQuietRevisionPath(t *testing.T) {
	dir := round5Repo(t)
	rev := strings.TrimSpace(round5Run(t, dir, "rev-parse", "HEAD").Stdout)
	round5File(t, dir, "hello.txt", "updated\n")
	for _, tc := range []struct {
		path string
		code int
	}{{"hello.txt", 1}, {"d/base", 0}} {
		r, e := Exec(context.Background(), dir, []string{"diff", "--quiet", rev, "--", tc.path})
		if e != nil || r.ExitCode != tc.code || r.Stdout != "" || r.Stderr != "" {
			t.Fatal(r, e)
		}
	}
}

func TestAlternateWorktreeAddAndCommitInput(t *testing.T) {
	dir := round5Repo(t)
	tree := t.TempDir()
	round5File(t, tree, "hello.txt", "alternate\n")
	round5File(t, tree, "d/base", "nested\n")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "index"))
	round5Run(t, dir, "read-tree", "HEAD")
	round5Run(t, dir, "--work-tree="+tree, "add", "--", "hello.txt", "d")
	if got := round5Run(t, dir, "diff", "--cached", "--name-only").Stdout; got != "d/base\nhello.txt\n" {
		t.Fatal(got)
	}
	oid := strings.TrimSpace(round5Run(t, dir, "rev-parse", "-q", "--verify", ":hello.txt").Stdout)
	if contents := round5Run(t, dir, "cat-file", "blob", oid).Stdout; contents != "alternate\n" {
		t.Fatal(contents)
	}
	tr := strings.TrimSpace(round5Run(t, dir, "write-tree").Stdout)
	ctx := WithCommandInput(context.Background(), strings.NewReader("one\n\ntwo\n"))
	r, e := Exec(ctx, dir, []string{"commit-tree", tr, "-p", "HEAD"})
	if e != nil || r.ExitCode != 0 {
		t.Fatal(r, e)
	}
	msg := round5Run(t, dir, "cat-file", "-p", strings.TrimSpace(r.Stdout)).Stdout
	if !strings.HasSuffix(msg, "\n\none\n\ntwo\n") {
		t.Fatal(msg)
	}
	for _, tc := range []struct {
		name string
		code int
	}{{"hello.txt", 1}, {"unchanged", 0}} {
		r, e := Exec(ctx, dir, []string{"diff", "--cached", "--quiet", "HEAD", "--", tc.name})
		if e != nil || r.ExitCode != tc.code || r.Stdout != "" {
			t.Fatal(r, e)
		}
	}
}
func TestQuietMergeConfigDisablesAutostash(t *testing.T) {
	dir := round5Repo(t)
	if got := round5Run(t, dir, "-c", "merge.autostash=false", "merge", "-q", "--ff-only", "HEAD").Stdout; got != "" {
		t.Fatal(got)
	}
}

func TestFastForwardRefLockPreservesWorktree(t *testing.T) {
	dir := round5Repo(t)
	round5Run(t, dir, "checkout", "-q", "-b", "side")
	round5File(t, dir, "hello.txt", "side\n")
	round5Run(t, dir, "commit", "-qam", "side")
	round5Run(t, dir, "checkout", "-q", "main")
	old := round5Run(t, dir, "rev-parse", "HEAD").Stdout
	round5File(t, dir, ".git/refs/heads/main.lock", "held")
	r, e := Exec(context.Background(), dir, []string{"merge", "--ff-only", "side"})
	if e == nil && r.ExitCode == 0 {
		t.Fatal("accepted held reference lock")
	}
	data, e := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if e != nil || string(data) != "hello\n" || round5Run(t, dir, "rev-parse", "HEAD").Stdout != old {
		t.Fatal(string(data), e)
	}
	if got := round5Run(t, dir, "status", "--porcelain").Stdout; got != "" {
		t.Fatal(got)
	}
}
func TestReadTreeMergeUpdatesFilesWithoutMovingBranch(t *testing.T) {
	dir := round5Repo(t)
	old := round5Run(t, dir, "rev-parse", "HEAD").Stdout
	round5Run(t, dir, "checkout", "-q", "-b", "side")
	round5File(t, dir, "hello.txt", "new\n")
	round5Run(t, dir, "commit", "-qam", "next")
	round5Run(t, dir, "checkout", "-q", "main")
	round5Run(t, dir, "read-tree", "-m", "-u", "HEAD", "side")
	data, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if err != nil || string(data) != "new\n" || round5Run(t, dir, "rev-parse", "HEAD").Stdout != old {
		t.Fatal(string(data), err)
	}
	if got := round5Run(t, dir, "diff", "--cached", "--name-only").Stdout; got != "hello.txt\n" {
		t.Fatal(got)
	}
}

func TestAlternateIndexPorcelainFromSubdirectory(t *testing.T) {
	dir := round5Repo(t)
	sub := filepath.Join(dir, "d")
	original := round5Run(t, dir, "write-tree").Stdout
	// Git resolves a relative GIT_INDEX_FILE from the worktree root.
	t.Setenv("GIT_INDEX_FILE", ".git/alternate")
	round5Run(t, sub, "read-tree", "HEAD")
	round5File(t, sub, "base", "edited\n")
	round5Run(t, sub, "add", "base")
	if got := round5Run(t, sub, "diff", "--cached", "--name-only").Stdout; got != "d/base\n" {
		t.Fatal(got)
	}
	round5Run(t, sub, "update-index", "-q", "--refresh")
	round5Run(t, sub, "reset", "-q", "HEAD", "--", "base")
	if got := round5Run(t, sub, "status", "--porcelain").Stdout; got != " M d/base\n" {
		t.Fatal(got)
	}
	round5Run(t, sub, "add", "base")
	round5Run(t, sub, "commit", "-qm", "from alternate")
	if got := round5Run(t, sub, "status", "--porcelain").Stdout; got != "" {
		t.Fatal(got)
	}
	t.Setenv("GIT_INDEX_FILE", "")
	if got := round5Run(t, dir, "write-tree").Stdout; got != original {
		t.Fatal(got, original)
	}
	if got := round5Run(t, dir, "cat-file", "blob", "HEAD:d/base").Stdout; got != "edited\n" {
		t.Fatal(got)
	}
}

func TestUpdateIndexCacheinfoAfterSeparator(t *testing.T) {
	dir := round5Repo(t)
	round5File(t, dir, "--cacheinfo", "literal\n")
	round5Run(t, dir, "update-index", "--add", "--", "--cacheinfo")
	if got := round5Run(t, dir, "ls-files", "--", "--cacheinfo").Stdout; got != "--cacheinfo\n" {
		t.Fatal(got)
	}
}

func TestAlternateIndexMissingParent(t *testing.T) {
	dir := round5Repo(t)
	parent := filepath.Join(t.TempDir(), "absent")
	t.Setenv("GIT_INDEX_FILE", filepath.Join(parent, "index"))
	res, err := Exec(context.Background(), dir, []string{"read-tree", "HEAD"})
	if err == nil && res.ExitCode == 0 {
		t.Fatal("read-tree created an index under a missing directory")
	}
	if _, err := os.Stat(parent); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
func TestHashObjectWithoutWriteLeavesObjectAbsent(t *testing.T) {
	dir := round5Repo(t)
	ctx := WithCommandInput(context.Background(), strings.NewReader("unwritten content\n"))
	hash, err := Exec(ctx, dir, []string{"hash-object", "--stdin"})
	if err != nil || hash.ExitCode != 0 {
		t.Fatal(hash, err)
	}
	r, err := Exec(ctx, dir, []string{"cat-file", "-e", strings.TrimSpace(hash.Stdout)})
	if err != nil || r.ExitCode == 0 {
		t.Fatal(r, err)
	}
}
