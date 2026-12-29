package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/memfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

func safetyRepo(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(os.Getenv("HOME"), ".config"))
	return setupTestRepo(t)
}
func safetyExec(t *testing.T, dir string, args ...string) *ExecResult {
	t.Helper()
	res, err := Exec(t.Context(), dir, args)
	if err != nil {
		t.Fatal(err)
	}
	return res
}
func TestCloneOccupiedDestination(t *testing.T) {
	src := safetyRepo(t)
	dst := t.TempDir()
	write(t, dst, "hello.txt", "original")
	for _, flag := range []string{"--local", "--shared", "--single-branch"} {
		res := safetyExec(t, src, "clone", flag, src, dst)
		if res.ExitCode != 128 || !strings.Contains(res.Stderr, "already exists and is not an empty directory") {
			t.Fatal(res)
		}
		data, _ := os.ReadFile(filepath.Join(dst, "hello.txt"))
		if string(data) != "original" {
			t.Fatal("destination changed")
		}
		if _, err := os.Stat(filepath.Join(dst, ".git")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}
func TestRepositoryEnvironmentRefusal(t *testing.T) {
	dir := safetyRepo(t)
	for _, key := range []string{"GIT_NAMESPACE", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, t.TempDir())
			r := safetyExec(t, dir, "branch", "wrong")
			if r.ExitCode == 0 || !strings.Contains(r.Stderr, key) {
				t.Fatal(r)
			}
		})
	}
	t.Setenv("GIT_DIR", ".git")
	if r := safetyExec(t, dir, "status", "--short"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}
func TestConfigExcludesProtectWork(t *testing.T) {
	dir := safetyRepo(t)
	ignore := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "git", "ignore")
	if err := os.MkdirAll(filepath.Dir(ignore), 0755); err != nil {
		t.Fatal(err)
	}
	for _, where := range []string{"default", "global", "local"} {
		if where != "default" {
			ignore = filepath.Join(t.TempDir(), "rules")
			flag := "--" + where
			mustRealGit(t, dir, "config", flag, "core.excludesFile", ignore)
		}
		write(t, filepath.Dir(ignore), filepath.Base(ignore), "personal\n")
		write(t, dir, "personal", "save")
		if r := safetyExec(t, dir, "clean", "-fd"); r.ExitCode != 0 {
			t.Fatal(r)
		}
		if _, err := os.Stat(filepath.Join(dir, "personal")); err != nil {
			t.Fatalf("%s: %v", where, err)
		}
		if r := safetyExec(t, dir, "add", "."); r.ExitCode != 0 {
			t.Fatal(r)
		}
		if got := mustRealGit(t, dir, "ls-files", "personal"); got != "" {
			t.Fatal(got)
		}
	}
}
func TestIntentCommitAndAssumeUnchanged(t *testing.T) {
	dir := safetyRepo(t)
	write(t, dir, "n", "content")
	if r := safetyExec(t, dir, "add", "-N", "n"); r.ExitCode != 0 {
		t.Fatal(r)
	}
	write(t, dir, "a", "staged")
	mustRealGit(t, dir, "add", "a")
	if r := safetyExec(t, dir, "commit", "-m", "a"); r.ExitCode != 0 {
		t.Fatal(r)
	}
	if got := mustRealGit(t, dir, "ls-tree", "HEAD", "n"); got != "" {
		t.Fatal(got)
	}
	if r := safetyExec(t, dir, "update-index", "--assume-unchanged", "hello.txt"); r.ExitCode != 0 {
		t.Fatal(r)
	}
	write(t, dir, "hello.txt", "hidden")
	if r := safetyExec(t, dir, "commit", "-am", "n"); r.ExitCode != 0 {
		t.Fatal(r)
	}
	if r := safetyExec(t, dir, "status", "--porcelain"); strings.Contains(r.Stdout, "hello.txt") {
		t.Fatal(r)
	}
	if got := mustRealGit(t, dir, "show", "HEAD:n"); got != "content" {
		t.Fatal(got)
	}
	if got := mustRealGit(t, dir, "show", "HEAD:hello.txt"); got != "hello world\n" {
		t.Fatalf("commit -am included assume-unchanged contents: %q", got)
	}
	if got := mustRealGit(t, dir, "ls-files", "-v", "hello.txt"); !strings.HasPrefix(got, "h ") {
		t.Fatal(got)
	}
}
func TestIndexPublicationFailure(t *testing.T) {
	dir := safetyRepo(t)
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, ".git", "index")
	before, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	idx := &index.Index{Version: 999}
	if err := repo.Storer.SetIndex(idx); err == nil {
		t.Fatal("invalid index accepted")
	}
	after, err := os.ReadFile(name)
	if err != nil || string(before) != string(after) {
		t.Fatal("failed encode changed index", err)
	}
}
func TestConfiguredCommitGuard(t *testing.T) {
	dir := safetyRepo(t)
	hooks := t.TempDir()
	mustRealGit(t, dir, "config", "core.hooksPath", hooks)
	// Hook programs write to the command's live stderr.
	live, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stderr
	os.Stderr = live
	t.Cleanup(func() { os.Stderr = saved; live.Close() })
	for _, name := range []string{"pre-commit", "prepare-commit-msg", "post-commit"} {
		p := filepath.Join(hooks, name)
		if err := os.WriteFile(p, []byte("skip"), 0755); err != nil {
			t.Fatal(err)
		}
		args := []string{"commit", "--allow-empty", "-m", "x"}
		if name == "prepare-commit-msg" {
			args = append(args, "--no-verify")
		}
		head := mustRealGit(t, dir, "rev-parse", "HEAD")
		r := safetyExec(t, dir, args...)
		output, err := os.ReadFile(live.Name())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(output), name) || (r.ExitCode == 0) != (name == "post-commit") {
			t.Fatal(r)
		}
		if r.ExitCode != 0 && head != mustRealGit(t, dir, "rev-parse", "HEAD") {
			t.Fatal("refused commit moved HEAD")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	mustRealGit(t, dir, "config", "commit.gpgsign", "true")
	if r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "x"); r.ExitCode == 0 {
		t.Fatal(r)
	}
	if r := safetyExec(t, dir, "commit", "--no-gpg-sign", "--allow-empty", "-m", "x"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}
func TestNamedPushSource(t *testing.T) {
	dir := safetyRepo(t)
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	name := head.Name().Short()
	mustRealGit(t, dir, "checkout", "-qb", "feat")
	write(t, dir, "feat", "feat")
	mustRealGit(t, dir, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "--allow-empty", "-qm", "feat")
	bare := t.TempDir()
	mustRealGit(t, bare, "init", "--bare", "-q")
	mustRealGit(t, dir, "remote", "add", "origin", bare)
	for _, arg := range []string{name, name + ":dst"} {
		if _, err := Push(PushOptions{RepoPath: dir, Branch: arg, Force: true}); err != nil {
			t.Fatal(err)
		}
	}
	for _, dst := range []string{name, "dst"} {
		if got := strings.TrimSpace(mustRealGit(t, bare, "rev-parse", dst)); got != head.Hash().String() {
			t.Fatal(dst, got)
		}
	}
	if _, err := Push(PushOptions{RepoPath: dir, Branch: "absent"}); err == nil {
		t.Fatal("missing source accepted")
	}
	remote := safetyRepo(t)
	mustRealGit(t, dir, "remote", "set-url", "origin", remote)
	if _, err := Push(PushOptions{RepoPath: dir, Branch: "feat:" + name, Force: true}); err == nil || !strings.Contains(err.Error(), "checked out") {
		t.Fatal(err)
	}
}
func TestResetFailureKeepsBranch(t *testing.T) {
	dir := safetyRepo(t)
	repo, _ := openRepo(dir)
	wt, _ := repo.Worktree()
	h, _ := repo.Head()
	err := wt.Reset(&gogit.ResetOptions{Mode: gogit.HardReset, Commit: plumbing.NewHash(strings.Repeat("f", 40))})
	if err == nil {
		t.Fatal("missing commit accepted")
	}
	after, e := repo.Head()
	if e != nil || after.Hash() != h.Hash() {
		t.Fatal("branch moved", err, e)
	}
}

func TestConversionRefusedBeforeAddOrCheckout(t *testing.T) {
	dir := safetyRepo(t)
	mustRealGit(t, dir, "config", "filter.local.clean", "cat")
	for _, attr := range []string{"filter=local", "ident", "working-tree-encoding=UTF-16"} {
		write(t, dir, ".gitattributes", "private "+attr+"\n")
		write(t, dir, "ordinary", "ok")
		write(t, dir, "private", "raw")
		r := safetyExec(t, dir, "add", "ordinary", "private")
		if r.ExitCode == 0 || !strings.Contains(r.Stderr, strings.Split(attr, "=")[0]) {
			t.Fatal(r)
		}
		if got := mustRealGit(t, dir, "ls-files", "ordinary", "private"); got != "" {
			t.Fatal(got)
		}
		if r := safetyExec(t, dir, "add", "ordinary"); r.ExitCode != 0 {
			t.Fatal(r)
		}
		mustRealGit(t, dir, "reset", "-q", "HEAD", "--", "ordinary")
	}
	mustRealGit(t, dir, "checkout", "-qb", "incoming")
	write(t, dir, ".gitattributes", "private ident\n")
	mustRealGit(t, dir, "add", ".gitattributes", "private")
	mustRealGit(t, dir, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "-qm", "attrs")
	mustRealGit(t, dir, "checkout", "-q", "-")
	before := mustRealGit(t, dir, "rev-parse", "HEAD")
	res, err := Exec(t.Context(), dir, []string{"merge", "incoming"})
	if err == nil && (res == nil || res.ExitCode == 0) {
		t.Fatal("accepted incoming conversion")
	}
	if after := mustRealGit(t, dir, "rev-parse", "HEAD"); after != before {
		t.Fatal("moved branch")
	}
	if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
		t.Fatal("checkout wrote private", err)
	}
}

func TestCommandIndexLockStagesPrivately(t *testing.T) {
	dir := safetyRepo(t)
	repo, err := openRepo(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".git", "index")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	release, err := lockWriteIndex(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		release(false, &err)
		if !errors.Is(err, index.ErrUnsupportedVersion) {
			t.Fatalf("lost encode error: %v", err)
		}
	}()
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	idx.Entries = nil
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(path + ".lock")
	if err != nil || !strings.HasPrefix(string(staged), "DIRC") {
		t.Fatal("index.lock contains no index", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(before) {
		t.Fatal("published too soon", err)
	}
	if err := repo.Storer.SetIndex(&index.Index{Version: 999}); err == nil {
		t.Fatal("bad index accepted")
	}
}

func TestFailureToWriteMergeKeepsBranch(t *testing.T) {
	dir := safetyRepo(t)
	head := mustRealGit(t, dir, "rev-parse", "HEAD")
	mustRealGit(t, dir, "checkout", "-qb", "incoming")
	write(t, dir, "later", "contents")
	mustRealGit(t, dir, "add", "later")
	mustRealGit(t, dir, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "-qm", "incoming")
	oid := strings.TrimSpace(mustRealGit(t, dir, "rev-parse", "HEAD:later"))
	mustRealGit(t, dir, "checkout", "-q", "-")
	if err := os.Remove(filepath.Join(dir, ".git", "objects", oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	res, err := Exec(t.Context(), dir, []string{"merge", "--quiet", "incoming"})
	if err == nil && (res == nil || res.ExitCode == 0) {
		t.Fatal("merged missing blob")
	}
	if after := mustRealGit(t, dir, "rev-parse", "HEAD"); after != head {
		t.Fatal("moved HEAD to", after)
	}
	if _, err := os.Stat(filepath.Join(dir, "later")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestConfigEnvironmentAndIncludes(t *testing.T) {
	dir := safetyRepo(t)
	before := mustRealGit(t, dir, "rev-parse", "HEAD")
	for _, key := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "1")
			r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "x")
			if r.ExitCode == 0 || !strings.Contains(r.Stderr, key) {
				t.Fatal(r)
			}
		})
	}
	if got := mustRealGit(t, dir, "rev-parse", "HEAD"); got != before {
		t.Fatal("refusal moved HEAD")
	}
	for _, key := range []string{"include.path", "includeIf.gitdir:*/.path"} {
		mustRealGit(t, dir, "config", key, filepath.Join(t.TempDir(), "absent"))
		if r := safetyExec(t, dir, "commit", "--allow-empty", "-m", "x"); r.ExitCode != 0 {
			t.Fatal(key, r)
		}
		mustRealGit(t, dir, "config", "--unset", key)
	}
}

func TestIgnoreConfigPrecedence(t *testing.T) {
	dir := safetyRepo(t)
	home := os.Getenv("HOME")
	system := filepath.Join(home, "system")
	xdg := filepath.Join(home, "xdg")
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	t.Setenv("XDG_CONFIG_HOME", xdg)
	configDir := filepath.Join(xdg, "git")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}
	for i, file := range []string{system, filepath.Join(configDir, "config"), filepath.Join(home, ".gitconfig"), filepath.Join(home, "explicit")} {
		if i == 3 {
			t.Setenv("GIT_CONFIG_GLOBAL", file)
		}
		rules := filepath.Join(home, fmt.Sprintf("rules%d", i))
		write(t, home, filepath.Base(rules), "precious\n")
		write(t, filepath.Dir(file), filepath.Base(file), "[core]\n excludesFile = "+rules+"\n")
		if i > 0 {
			write(t, home, fmt.Sprintf("rules%d", i-1), "unused\n")
		}
		write(t, dir, "precious", "keep")
		if r := safetyExec(t, dir, "clean", "-fd"); r.ExitCode != 0 {
			t.Fatal(r)
		}
		if _, err := os.Stat(filepath.Join(dir, "precious")); err != nil {
			t.Fatalf("config %s: %v", file, err)
		}
	}
}

func TestNoVerifyKeepsMessageHook(t *testing.T) {
	dir := safetyRepo(t)
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(hook), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("skip"), 0755); err != nil {
		t.Fatal(err)
	}
	if r := safetyExec(t, dir, "commit", "--allow-empty", "-qm", "--no-verify"); r.ExitCode == 0 {
		t.Fatal("message bypassed hook", r)
	}
	if r := safetyExec(t, dir, "commit", "--no-verify", "--allow-empty", "-m", "x"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}

type shortIndexFS struct {
	billy.Filesystem
	full bool
}
type shortIndexFile struct{ billy.File }

func (f shortIndexFile) Write(data []byte) (int, error) {
	n, err := f.File.Write(data[:len(data)/2])
	if err != nil {
		return n, err
	}
	return n, syscall.ENOSPC
}
func (fs *shortIndexFS) OpenFile(name string, flags int, mode os.FileMode) (billy.File, error) {
	f, err := fs.Filesystem.OpenFile(name, flags, mode)
	if err == nil && fs.full && name == "index.lock" && flags&os.O_WRONLY != 0 {
		return shortIndexFile{f}, nil
	}
	return f, err
}
func TestIndexFullDiskPreservesOriginal(t *testing.T) {
	fs := &shortIndexFS{Filesystem: memfs.New()}
	store := filesystem.NewStorage(fs, cache.NewObjectLRUDefault())
	initial := &index.Index{Version: 2}
	initial.Add("old")
	if err := store.SetIndex(initial); err != nil {
		t.Fatal(err)
	}
	fs.full = true
	if err := store.SetIndex(&index.Index{Version: 2}); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("write error = %v", err)
	}
	got, err := store.Index()
	if err != nil || len(got.Entries) != 1 || got.Entries[0].Name != "old" {
		t.Fatal("lost original index", got, err)
	}
	if _, err := fs.Stat("index.lock"); !os.IsNotExist(err) {
		t.Fatal("failed writer left lock", err)
	}
}

func TestTagSigningRefusal(t *testing.T) {
	dir := safetyRepo(t)
	mustRealGit(t, dir, "config", "tag.gpgsign", "true")
	if r := safetyExec(t, dir, "tag", "candidate"); r.ExitCode == 0 || !strings.Contains(r.Stderr, "tag.gpgsign") {
		t.Fatal(r)
	}
	if got := mustRealGit(t, dir, "tag", "--list", "candidate"); got != "" {
		t.Fatal(got)
	}
	if r := safetyExec(t, dir, "tag", "--no-gpg-sign", "candidate"); r.ExitCode != 0 {
		t.Fatal(r)
	}
}

func TestRelativeGitDirKeepsLocalConfig(t *testing.T) {
	dir := safetyRepo(t)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	mustRealGit(t, dir, "config", "commit.gpgsign", "true")
	t.Setenv("GIT_DIR", "../.git")
	r := safetyExec(t, sub, "commit", "--allow-empty", "-m", "test")
	if r.ExitCode == 0 || !strings.Contains(r.Stderr, "commit.gpgsign") {
		t.Fatal(r)
	}
}

func TestHostRequiresOptIn(t *testing.T) {
	dir := safetyRepo(t)
	t.Setenv("PATH", t.TempDir())
	for _, args := range [][]string{{"diff", "--cached", "--name-only", "--unsupported-form"}, {"ls-remote", "--unsupported-form"}} {
		if _, err := ExecOrExternal(t.Context(), dir, args, false); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%v: %v", args, err)
		}
		if _, err := RunChecked(t.Context(), dir, args); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("RunChecked %v: %v", args, err)
		}
	}
}

func TestMergePreservesUnrelatedEdits(t *testing.T) {
	for _, mode := range []string{"fast-forward", "already staged", "no-ff", "diverged", "partial", "staged", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			dir := safetyRepo(t)
			setLocalIdentity(t, dir)
			main := currentBranch(t, dir)
			mustRealGit(t, dir, "checkout", "-qb", "side")
			write(t, dir, "added", "incoming")
			mustRealGit(t, dir, "add", "added")
			if mode == "partial" {
				// Git can store a symlink target longer than the filesystem permits.
				write(t, dir, "blob", strings.Repeat("x", 65536))
				hash := strings.TrimSpace(mustRealGit(t, dir, "hash-object", "-w", "blob"))
				mustRealGit(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+hash+",z-link")
			}
			mustRealGit(t, dir, "commit", "-qm", "side")
			mustRealGit(t, dir, "checkout", "-q", main)
			if mode == "diverged" || mode == "staged" || mode == "conflict" {
				name := "ours"
				if mode == "conflict" {
					name = "added"
				}
				commitFiles(t, dir, map[string]string{name: "ours"}, "ours")
			}
			head := mustRealGit(t, dir, "rev-parse", "HEAD")
			write(t, dir, "hello.txt", "local")
			args := []string{"merge", "-q"}
			if mode == "no-ff" {
				args = append(args, "--no-ff")
			}
			if mode == "staged" {
				mustRealGit(t, dir, "add", "hello.txt")
			}
			wantAdded := "incoming"
			if mode == "already staged" {
				mustRealGit(t, dir, "checkout", "side", "--", "added")
				wantAdded = "edited after staging"
				write(t, dir, "added", wantAdded)
			}
			res, err := Exec(t.Context(), dir, append(args, "side"))
			if got := readFile(t, dir, "hello.txt"); got != "local" {
				t.Fatal("local contents:", got)
			}
			after := mustRealGit(t, dir, "rev-parse", "HEAD")
			switch mode {
			case "partial":
				if err == nil || !strings.Contains(err.Error(), "added") || after != head || readFile(t, dir, "added") != "incoming" {
					t.Fatalf("partial merge: %v, %v, HEAD %s", res, err, after)
				}
			case "staged", "conflict":
				want := 2
				if mode == "conflict" {
					want = 1
				}
				if err != nil || res.ExitCode != want || after != head {
					t.Fatalf("merge: %v, %v, HEAD %s", res, err, after)
				}
			default:
				if err != nil || res.ExitCode != 0 || after == head || readFile(t, dir, "added") != wantAdded {
					t.Fatalf("merge: %v, %v, HEAD %s", res, err, after)
				}
			}
		})
	}
}

func TestCheckoutProtectsRecreatedStagedDeletion(t *testing.T) {
	dir := safetyRepo(t)
	setLocalIdentity(t, dir)
	commitFiles(t, dir, map[string]string{"gone": "tracked"}, "add gone")
	before := mustRealGit(t, dir, "rev-parse", "HEAD")
	mustRealGit(t, dir, "rm", "gone")
	write(t, dir, "gone", "replacement")
	res := safetyExec(t, dir, "checkout", "-q", "HEAD~1")
	if res.ExitCode != 1 || !strings.Contains(res.Stderr, "gone") || mustRealGit(t, dir, "rev-parse", "HEAD") != before || readFile(t, dir, "gone") != "replacement" {
		t.Fatal(res)
	}
}

// A caller that opts in gets the reading forms that the engine does not serve
// from the host git; writes never, and nothing while a host git is refused.
func TestHostReadsAreTheCallersChoice(t *testing.T) {
	dir := safetyRepo(t)
	mustRealGit(t, dir, "mv", "hello.txt", "moved.txt")
	write(t, dir, "new", "new\n")
	mustRealGit(t, dir, "add", "new")
	t.Setenv("PATH", filepath.Dir(realGitBin(t)))
	native := []string{"log", "--no-merges", "--format=%h"}
	if r, err := ExecOrExternal(t.Context(), dir, native, false); err != nil || r.ExitCode != 0 || r.Stdout != mustRealGit(t, dir, native...) {
		t.Errorf("native no-merges: %+v %v", r, err)
	}
	reads := [][]string{{"log", "--no-merges", "--format=%h", "--simplify-merges"}, {"diff", "--cached", "--name-only", "--diff-filter=A"}, {"ls-remote", "--upload-pack=git-upload-pack", "."}}
	allowed := WithHostReads(t.Context())
	for _, args := range reads {
		if _, err := ExecOrExternal(t.Context(), dir, args, false); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%v without the choice: %v", args, err)
		}
		if r, err := ExecOrExternal(allowed, dir, args, false); err != nil || r.ExitCode != 0 || r.Stdout != mustRealGit(t, dir, args...) {
			t.Errorf("%v: %+v %v", args, r, err)
		}
	}
	for _, args := range [][]string{{"rebase", "HEAD"}, {"commit", "--unsupported-form"}, {"log", "--", "--format=%h", "--no-merges"}} {
		if r, err := ExecOrExternal(allowed, dir, args, false); err == nil && args[0] != "log" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	t.Setenv(HostFallbackEnv, "refused")
	for _, args := range reads {
		if _, err := ExecOrExternal(allowed, dir, args, false); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%v while refused: %v", args, err)
		}
	}
}
