package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// setupTestRepo creates a temp directory with an initialized git repo and one commit.
func setupTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("git init: %v", err)
	}

	// Create a file and commit it
	testFile := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(testFile, []byte("hello world\n"), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("worktree: %v", err)
	}

	if _, err := wt.Add("hello.txt"); err != nil {
		t.Fatalf("add: %v", err)
	}

	_, err = wt.Commit("initial commit", &gogit.CommitOptions{
		Author: &object.Signature{
			Name:  "Test User",
			Email: "test@example.com",
			When:  time.Now(),
		},
	})
	if err != nil {
		t.Fatalf("commit: %v", err)
	}

	return dir
}

func TestNativeRevParse_IsInsideWorkTree(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeRevParse(context.Background(), dir, []string{"--is-inside-work-tree"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Stdout != "true\n" {
		t.Errorf("got %q, want %q", result.Stdout, "true\n")
	}
}

func TestNativeRevParse_IsInsideWorkTree_OutsideRepo(t *testing.T) {
	tempDir := t.TempDir()
	result, err := nativeRevParse(context.Background(), tempDir, []string{"--is-inside-work-tree"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.ExitCode != 128 {
		t.Errorf("got exit code %d, want 128", result.ExitCode)
	}
	if !strings.Contains(result.Stderr, "fatal: not a git repository") {
		t.Errorf("got stderr %q, want fatal: not a git repository", result.Stderr)
	}
}

func TestNativeRevParse_ShowToplevel(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeRevParse(context.Background(), dir, []string{"--show-toplevel"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		want = r // go-git reports the physical root (macOS /var → /private/var)
	}
	want = filepath.ToSlash(filepath.Clean(want)) // host git prints C:/... on Windows
	if got := strings.TrimSpace(result.Stdout); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if strings.HasSuffix(result.Stdout, "/\n") {
		t.Errorf("expected no trailing slash on show-toplevel, got %q", result.Stdout)
	}
}

func TestNativeRevParse_ShowToplevel_Subdir(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)
	subdir := filepath.Join(dir, "sub", "dir")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	result, err := nativeRevParse(context.Background(), subdir, []string{"--show-toplevel"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		want = r
	}
	want = filepath.ToSlash(filepath.Clean(want)) // host git prints C:/... on Windows
	if got := strings.TrimSpace(result.Stdout); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestNativeRevParse_ShowToplevel_OutsideRepo(t *testing.T) {
	tempDir := t.TempDir()
	result, err := nativeRevParse(context.Background(), tempDir, []string{"--show-toplevel"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.ExitCode != 128 {
		t.Errorf("got exit code %d, want 128", result.ExitCode)
	}
	if !strings.Contains(result.Stderr, "fatal: not a git repository") {
		t.Errorf("got stderr %q, want fatal: not a git repository", result.Stderr)
	}
}

func TestNativeRevParse_ShowPrefix(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// At repo root: show-prefix is empty string + \n
	resRoot, err := nativeRevParse(context.Background(), dir, []string{"--show-prefix"})
	if err != nil {
		t.Fatalf("unexpected error at root: %v", err)
	}
	if resRoot.Stdout != "\n" {
		t.Errorf("got root prefix %q, want %q", resRoot.Stdout, "\n")
	}

	// In subdirectory: show-prefix has trailing slash
	subdir := filepath.Join(dir, "sub", "dir")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	resSub, err := nativeRevParse(context.Background(), subdir, []string{"--show-prefix"})
	if err != nil {
		t.Fatalf("unexpected error at subdir: %v", err)
	}
	if resSub.Stdout != "sub/dir/\n" {
		t.Errorf("got subdir prefix %q, want %q", resSub.Stdout, "sub/dir/\n")
	}

	// Outside repo: fatal exit 128
	tempDir := t.TempDir()
	resOutside, err := nativeRevParse(context.Background(), tempDir, []string{"--show-prefix"})
	if err != nil {
		t.Fatalf("unexpected error outside repo: %v", err)
	}
	if resOutside.ExitCode != 128 || !strings.Contains(resOutside.Stderr, "fatal: not a git repository") {
		t.Errorf("outside repo got code=%d stderr=%q", resOutside.ExitCode, resOutside.Stderr)
	}
}

func TestNativeRevParse_GitDir(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)
	wantRoot := dir
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		wantRoot = r
	}
	wantRoot = filepath.Clean(wantRoot)

	// At repo root: git-dir is .git\n
	resRoot, err := nativeRevParse(context.Background(), dir, []string{"--git-dir"})
	if err != nil {
		t.Fatalf("unexpected error at root: %v", err)
	}
	if resRoot.Stdout != ".git\n" {
		t.Errorf("got root git-dir %q, want .git\n", resRoot.Stdout)
	}

	// In subdirectory: git-dir is absolute path to .git
	subdir := filepath.Join(dir, "sub", "dir")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	resSub, err := nativeRevParse(context.Background(), subdir, []string{"--git-dir"})
	if err != nil {
		t.Fatalf("unexpected error at subdir: %v", err)
	}
	wantGitDir := filepath.ToSlash(filepath.Join(wantRoot, ".git")) + "\n"
	if resSub.Stdout != wantGitDir {
		t.Errorf("got subdir git-dir %q, want %q", resSub.Stdout, wantGitDir)
	}

	// --absolute-git-dir always returns full path
	resAbsRoot, err := nativeRevParse(context.Background(), dir, []string{"--absolute-git-dir"})
	if err != nil {
		t.Fatalf("unexpected error --absolute-git-dir: %v", err)
	}
	if resAbsRoot.Stdout != wantGitDir {
		t.Errorf("got --absolute-git-dir %q, want %q", resAbsRoot.Stdout, wantGitDir)
	}

	// Outside repo: fatal exit 128
	tempDir := t.TempDir()
	resOutside, err := nativeRevParse(context.Background(), tempDir, []string{"--git-dir"})
	if err != nil {
		t.Fatalf("unexpected error outside repo: %v", err)
	}
	if resOutside.ExitCode != 128 || !strings.Contains(resOutside.Stderr, "fatal: not a git repository") {
		t.Errorf("outside repo got code=%d stderr=%q", resOutside.ExitCode, resOutside.Stderr)
	}
}

func TestNativeRevParse_AbbrevRefHEAD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeRevParse(context.Background(), dir, []string{"--abbrev-ref", "HEAD"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := strings.TrimSpace(result.Stdout)
	if got != "master" {
		t.Errorf("got %q, want %q", got, "master")
	}
}

func TestNativeRevParse_ShortHEAD(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeRevParse(context.Background(), dir, []string{"--short", "HEAD"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := strings.TrimSpace(result.Stdout)
	if len(got) != 7 {
		t.Errorf("expected 7-char short hash, got %q (len=%d)", got, len(got))
	}
}

func TestNativeRevParse_BareRefAndVerify(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Bare ref HEAD
	resHead, err := nativeRevParse(context.Background(), dir, []string{"HEAD"})
	if err != nil {
		t.Fatalf("unexpected error HEAD: %v", err)
	}
	if len(strings.TrimSpace(resHead.Stdout)) != 40 {
		t.Errorf("got %q, expected 40-char SHA", resHead.Stdout)
	}

	// Verify HEAD
	resVerify, err := nativeRevParse(context.Background(), dir, []string{"--verify", "HEAD"})
	if err != nil {
		t.Fatalf("unexpected error --verify HEAD: %v", err)
	}
	if resVerify.Stdout != resHead.Stdout {
		t.Errorf("verify HEAD got %q, want %q", resVerify.Stdout, resHead.Stdout)
	}

	// Verify missing ref
	resMissing, err := nativeRevParse(context.Background(), dir, []string{"--verify", "nonexistent"})
	if err != nil {
		t.Fatalf("unexpected error --verify nonexistent: %v", err)
	}
	if resMissing.ExitCode != 128 {
		t.Errorf("got exit code %d, want 128", resMissing.ExitCode)
	}

	// Verify quiet missing ref
	resQuiet, err := nativeRevParse(context.Background(), dir, []string{"--verify", "-q", "nonexistent"})
	if err != nil {
		t.Fatalf("unexpected error --verify -q nonexistent: %v", err)
	}
	if resQuiet.ExitCode != 1 || resQuiet.Stderr != "" {
		t.Errorf("got exit code %d stderr %q, want 1 and empty stderr", resQuiet.ExitCode, resQuiet.Stderr)
	}
}

func TestNativeRevParse_UnsupportedFlags(t *testing.T) {
	dir := setupTestRepo(t)
	_, err := nativeRevParse(context.Background(), dir, []string{"--unsupported-future-flag"})
	if !errors.Is(err, ErrUnsupported) {
		t.Errorf("got error %v, want ErrUnsupported", err)
	}
}

func TestNativeStatus_Clean(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeStatus(context.Background(), dir, []string{"--porcelain"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Stdout != "" {
		t.Errorf("expected empty status for clean repo, got %q", result.Stdout)
	}
	for _, args := range [][]string{nil, {"-b"}} {
		result, err := nativeStatus(context.Background(), dir, args)
		if err != nil || result.Stdout != "On branch master\nnothing to commit, working tree clean\n" {
			t.Errorf("status %v: got %+v, %v", args, result, err)
		}
	}
}

func TestNativeStatus_Modified(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Modify the file
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("modified\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	result, err := nativeStatus(context.Background(), dir, []string{"--short"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Stdout, "hello.txt") {
		t.Errorf("expected hello.txt in status output, got %q", result.Stdout)
	}
}

func TestNativeLog_Oneline(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeLog(context.Background(), dir, []string{"--oneline", "-1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Stdout, "initial commit") {
		t.Errorf("expected 'initial commit' in output, got %q", result.Stdout)
	}
	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	if len(lines) != 1 {
		t.Errorf("expected 1 line, got %d", len(lines))
	}
}

func TestNativeLog_Default(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeLog(context.Background(), dir, []string{"-1"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Stdout, "commit ") {
		t.Errorf("expected 'commit ' in output, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Author: Test User") {
		t.Errorf("expected author in output, got %q", result.Stdout)
	}
}

func TestNativeAdd_And_Commit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create a new file
	newFile := filepath.Join(dir, "new.txt")
	if err := os.WriteFile(newFile, []byte("new content\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Add it
	result, err := nativeAdd(context.Background(), dir, []string{"new.txt"})
	if err != nil {
		t.Fatalf("add error: %v", err)
	}

	// Commit it
	result, err = nativeCommit(context.Background(), dir, []string{"-m", "add new file"})
	if err != nil {
		t.Fatalf("commit error: %v", err)
	}
	if !strings.Contains(result.Stdout, "add new file") {
		t.Errorf("expected commit message in output, got %q", result.Stdout)
	}
}

func TestNativeBranch_List(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeBranch(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("branch error: %v", err)
	}
	if !strings.Contains(result.Stdout, "master") {
		t.Errorf("expected 'master' in branch list, got %q", result.Stdout)
	}
}

func TestNativeBranch_CreateAndCheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create branch
	result, err := nativeBranch(context.Background(), dir, []string{"feature"})
	if err != nil {
		t.Fatalf("create branch: %v", err)
	}

	// Checkout
	result, err = nativeCheckout(context.Background(), dir, []string{"feature"})
	if err != nil {
		t.Fatalf("checkout: %v", err)
	}
	if !strings.Contains(result.Stderr, "feature") {
		t.Errorf("expected 'feature' in output, got %q", result.Stderr)
	}

	// Verify HEAD
	result, err = nativeRevParse(context.Background(), dir, []string{"--abbrev-ref", "HEAD"})
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	if strings.TrimSpace(result.Stdout) != "feature" {
		t.Errorf("expected HEAD on 'feature', got %q", result.Stdout)
	}
}

func TestNativeBranch_CreateAtStartPoint(t *testing.T) {
	dir := setupTestRepo(t)
	ctx := context.Background()
	base, err := nativeRevParse(ctx, dir, []string{"HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nativeBranch(ctx, dir, []string{"later"}); err != nil {
		t.Fatalf("branch later: %v", err)
	}
	if _, err := nativeCheckout(ctx, dir, []string{"later"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "later.txt"), []byte("later\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeAdd(ctx, dir, []string{"later.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nativeCommit(ctx, dir, []string{"-m", "later"}); err != nil {
		t.Fatal(err)
	}

	res, err := ExecOrExternal(ctx, dir, []string{"branch", "from-base", strings.TrimSpace(base.Stdout)}, false)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("native branch from-base <start>: result=%+v err=%v", res, err)
	}
	got, err := nativeRevParse(ctx, dir, []string{"from-base"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got.Stdout) != strings.TrimSpace(base.Stdout) {
		t.Fatalf("from-base = %q, want %q", got.Stdout, base.Stdout)
	}

	res, err = ExecOrExternal(ctx, dir, []string{"branch", "from-base"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode == 0 || !strings.Contains(res.Stderr, "already exists") {
		t.Fatalf("duplicate branch = %+v, want already-exists refusal", res)
	}
}

func TestNativeCheckout_CreateBranch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	result, err := nativeCheckout(context.Background(), dir, []string{"-b", "new-branch"})
	if err != nil {
		t.Fatalf("checkout -b: %v", err)
	}
	// Host git reports the switch on stderr.
	if !strings.Contains(result.Stderr, "new-branch") {
		t.Errorf("expected 'new-branch' in stderr, got %q", result.Stderr)
	}
}

func TestNativeRemote_GetURL(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Add a remote
	repo, _ := gogit.PlainOpen(dir)
	_, err := repo.CreateRemote(&config.RemoteConfig{
		Name: "origin",
		URLs: []string{"https://github.com/test/repo.git"},
	})
	if err != nil {
		t.Fatalf("create remote: %v", err)
	}

	result, err := nativeRemote(context.Background(), dir, []string{"get-url", "origin"})
	if err != nil {
		t.Fatalf("remote get-url: %v", err)
	}
	expected := "https://github.com/test/repo.git\n"
	if result.Stdout != expected {
		t.Errorf("got %q, want %q", result.Stdout, expected)
	}
}

func TestNativeStash_ReturnsNotImplemented(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	// Stash is implemented (S252.2); what stays loud is the unrouted
	// surface: unknown subcommands and index-tracking flags.
	for _, argv := range [][]string{
		{"drop"},
		{"push", "--index"},
	} {
		if _, err := nativeStash(context.Background(), t.TempDir(), argv); err != ErrUnsupported {
			t.Errorf("stash %v err = %v, want ErrUnsupported", argv, err)
		}
	}
}

func TestNativeMerge_FastForward(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create a feature branch and add a commit
	repo, _ := gogit.PlainOpen(dir)
	wt, _ := repo.Worktree()

	err := wt.Checkout(&gogit.CheckoutOptions{
		Branch: "refs/heads/feature",
		Create: true,
	})
	if err != nil {
		t.Fatalf("checkout: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	wt.Add("feature.txt")
	wt.Commit("feature commit", &gogit.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	})

	// Switch back to master
	err = wt.Checkout(&gogit.CheckoutOptions{
		Branch: "refs/heads/master",
	})
	if err != nil {
		t.Fatalf("checkout master: %v", err)
	}

	// Merge feature into master (fast-forward)
	result, err := nativeMerge(context.Background(), dir, []string{"feature"})
	if err != nil {
		t.Fatalf("merge error: %v", err)
	}
	if !strings.Contains(result.Stdout, "Fast-forward") {
		t.Errorf("expected fast-forward in output, got %q", result.Stdout)
	}

	// Verify feature.txt exists after merge
	if _, err := os.Stat(filepath.Join(dir, "feature.txt")); os.IsNotExist(err) {
		t.Error("feature.txt should exist after merge")
	}
}

func TestNativeReset(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create and stage a new file
	newFile := filepath.Join(dir, "staged.txt")
	if err := os.WriteFile(newFile, []byte("staged content\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	repo, _ := gogit.PlainOpen(dir)
	wt, _ := repo.Worktree()
	if _, err := wt.Add("staged.txt"); err != nil {
		t.Fatalf("add: %v", err)
	}

	// Verify it's staged (Added = 65 = 'A')
	status, _ := wt.Status()
	if status.File("staged.txt").Staging != gogit.Added {
		t.Fatalf("file should be staged (Added) before reset, got %v", status.File("staged.txt").Staging)
	}

	// Reset (unstage all)
	if _, err := nativeReset(context.Background(), dir, []string{"HEAD"}); err != nil {
		t.Fatalf("reset error: %v", err)
	}

	// Verify file is no longer staged as Added.
	// After reset, a newly added file (not in HEAD) becomes untracked ('?').
	status, _ = wt.Status()
	fs := status.File("staged.txt")
	if fs.Staging == gogit.Added {
		t.Errorf("file should not be staged as Added after reset, got staging=%v", fs.Staging)
	}
}

func TestNativeShow(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Get HEAD hash
	repo, _ := gogit.PlainOpen(dir)
	head, _ := repo.Head()
	hash := head.Hash().String()

	result, err := nativeShow(context.Background(), dir, []string{hash})
	if err != nil {
		t.Fatalf("show error: %v", err)
	}
	if !strings.Contains(result.Stdout, "commit "+hash) {
		t.Errorf("expected commit hash in output, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "Author: Test User") {
		t.Errorf("expected author in output, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "initial commit") {
		t.Errorf("expected commit message in output, got %q", result.Stdout)
	}
	// Should include the patch for the initial commit
	if !strings.Contains(result.Stdout, "hello") {
		t.Errorf("expected patch content in output, got %q", result.Stdout)
	}
}

func TestNativeLogSince(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := t.TempDir()

	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("git init: %v", err)
	}

	wt, _ := repo.Worktree()

	// Create an old commit (2 days ago)
	oldFile := filepath.Join(dir, "old.txt")
	if err := os.WriteFile(oldFile, []byte("old\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	wt.Add("old.txt")
	oldTime := time.Now().Add(-48 * time.Hour)
	wt.Commit("old commit", &gogit.CommitOptions{
		Author:    &object.Signature{Name: "Test", Email: "t@t.com", When: oldTime},
		Committer: &object.Signature{Name: "Test", Email: "t@t.com", When: oldTime},
	})

	// Create a recent commit (now)
	newFile := filepath.Join(dir, "new.txt")
	if err := os.WriteFile(newFile, []byte("new\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	wt.Add("new.txt")
	now := time.Now()
	wt.Commit("recent commit", &gogit.CommitOptions{
		Author:    &object.Signature{Name: "Test", Email: "t@t.com", When: now},
		Committer: &object.Signature{Name: "Test", Email: "t@t.com", When: now},
	})

	// Log with --since=1 day ago (should only show recent commit)
	sinceDate := time.Now().Add(-24 * time.Hour).Format("2006-01-02")
	result, err := nativeLog(context.Background(), dir, []string{"--oneline", "--since=" + sinceDate})
	if err != nil {
		t.Fatalf("log error: %v", err)
	}
	if !strings.Contains(result.Stdout, "recent commit") {
		t.Errorf("expected 'recent commit' in output, got %q", result.Stdout)
	}
	if strings.Contains(result.Stdout, "old commit") {
		t.Errorf("should not contain 'old commit', got %q", result.Stdout)
	}
}

func TestNativeBranchListAll(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create a second branch
	repo, _ := gogit.PlainOpen(dir)
	head, _ := repo.Head()
	ref := plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), head.Hash())
	_ = repo.Storer.SetReference(ref)

	// List with -a (all branches)
	result, err := nativeBranch(context.Background(), dir, []string{"-a"})
	if err != nil {
		t.Fatalf("branch -a error: %v", err)
	}
	if !strings.Contains(result.Stdout, "master") {
		t.Errorf("expected 'master' in output, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "feature") {
		t.Errorf("expected 'feature' in output, got %q", result.Stdout)
	}
}

func TestNativeBranchContains(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Get HEAD hash (the initial commit)
	repo, _ := gogit.PlainOpen(dir)
	head, _ := repo.Head()
	commitHash := head.Hash().String()[:7]

	// Create a second branch at HEAD
	ref := plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), head.Hash())
	_ = repo.Storer.SetReference(ref)

	// --contains should show both branches
	result, err := nativeBranch(context.Background(), dir, []string{"--contains", commitHash})
	if err != nil {
		t.Fatalf("branch --contains error: %v", err)
	}
	if !strings.Contains(result.Stdout, "master") {
		t.Errorf("expected 'master' in output, got %q", result.Stdout)
	}
	if !strings.Contains(result.Stdout, "feature") {
		t.Errorf("expected 'feature' in output, got %q", result.Stdout)
	}
}

func TestNativeMergeBase(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create a second commit on a branch
	repo, _ := gogit.PlainOpen(dir)
	wt, _ := repo.Worktree()

	// Get current HEAD hash (will be the merge base)
	head, _ := repo.Head()
	baseHash := head.Hash().String()

	// Create branch and add a commit
	err := wt.Checkout(&gogit.CheckoutOptions{
		Branch: "refs/heads/feature",
		Create: true,
	})
	if err != nil {
		t.Fatalf("checkout: %v", err)
	}

	if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	wt.Add("feature.txt")
	wt.Commit("feature commit", &gogit.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@t.com", When: time.Now()},
	})

	// merge-base between master and feature should be the initial commit
	result, err := nativeMergeBase(context.Background(), dir, []string{"master", "feature"})
	if err != nil {
		t.Fatalf("merge-base: %v", err)
	}
	got := strings.TrimSpace(result.Stdout)
	if got != baseHash {
		t.Errorf("got %q, want %q", got, baseHash)
	}
}

func TestNativeTag(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Create a lightweight tag
	result, err := nativeTag(context.Background(), dir, []string{"v1.0"})
	if err != nil {
		t.Fatalf("create tag: %v", err)
	}

	// List tags
	result, err = nativeTag(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if !strings.Contains(result.Stdout, "v1.0") {
		t.Errorf("expected 'v1.0' in tag list, got %q", result.Stdout)
	}

	// Create annotated tag
	result, err = nativeTag(context.Background(), dir, []string{"-a", "v2.0", "-m", "release 2.0"})
	if err != nil {
		t.Fatalf("create annotated tag: %v", err)
	}

	// List all tags
	result, err = nativeTag(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if !strings.Contains(result.Stdout, "v2.0") {
		t.Errorf("expected 'v2.0' in tag list, got %q", result.Stdout)
	}

	// Delete tag
	result, err = nativeTag(context.Background(), dir, []string{"-d", "v1.0"})
	if err != nil {
		t.Fatalf("delete tag: %v", err)
	}
	if !strings.Contains(result.Stdout, "Deleted") {
		t.Errorf("expected 'Deleted' in output, got %q", result.Stdout)
	}

	// Verify deleted
	result, err = nativeTag(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("list tags: %v", err)
	}
	if strings.Contains(result.Stdout, "v1.0") {
		t.Errorf("tag 'v1.0' should have been deleted, got %q", result.Stdout)
	}
}

func TestNativeFetch(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Add a remote
	repo, _ := gogit.PlainOpen(dir)
	_, err := repo.CreateRemote(&config.RemoteConfig{
		Name: "origin",
		URLs: []string{dir}, // point to self for testing
	})
	if err != nil {
		t.Fatalf("create remote: %v", err)
	}

	// Fetch from origin — should succeed (already up to date)
	if _, err := nativeFetch(context.Background(), dir, nil); err != nil {
		t.Fatalf("fetch error: %v", err)
	}
}

func TestNativeGrep(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// Search for "hello" in tracked files
	result, err := nativeGrep(context.Background(), dir, []string{"hello"})
	if err != nil {
		t.Fatalf("grep error: %v", err)
	}
	if result.Stdout != "hello.txt:hello world\n" { // line numbers only with -n, like host git
		t.Errorf("expected match in output, got %q", result.Stdout)
	}
	result, err = nativeGrep(context.Background(), dir, []string{"-n", "hello"})
	if err != nil {
		t.Fatalf("grep -n error: %v", err)
	}
	if result.Stdout != "hello.txt:1:hello world\n" {
		t.Errorf("grep -n: got %q", result.Stdout)
	}

	// Without file names
	for form, want := range map[string]string{"-h": "hello world\n", "-hn": "1:hello world\n", "-hc": "1\n", "-hl": "hello.txt\n", "-hH": "hello.txt:hello world\n"} {
		if result, err := nativeGrep(context.Background(), dir, []string{form, "hello", "HEAD", "--", "."}); err != nil || result.Stdout != strings.ReplaceAll(want, "hello.txt", "HEAD:hello.txt") {
			t.Errorf("grep %s: %+v, %v", form, result, err)
		}
	}

	// Case insensitive search
	result, err = nativeGrep(context.Background(), dir, []string{"-i", "HELLO"})
	if err != nil {
		t.Fatalf("grep -i error: %v", err)
	}
	if !strings.Contains(result.Stdout, "hello.txt") {
		t.Errorf("expected match for case insensitive, got %q", result.Stdout)
	}

	// Files only
	result, err = nativeGrep(context.Background(), dir, []string{"-l", "hello"})
	if err != nil {
		t.Fatalf("grep -l error: %v", err)
	}
	if strings.TrimSpace(result.Stdout) != "hello.txt" {
		t.Errorf("expected just filename, got %q", result.Stdout)
	}

	// No match
	result, err = nativeGrep(context.Background(), dir, []string{"nonexistent_pattern_xyz"})
	if err != nil {
		t.Fatalf("grep no match error: %v", err)
	}
	if result.ExitCode != 1 {
		t.Errorf("expected exit code 1 for no match, got %d", result.ExitCode)
	}
}

func TestNativeLsFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping in short mode")
	}
	dir := setupTestRepo(t)

	// List tracked files
	result, err := nativeLsFiles(context.Background(), dir, nil)
	if err != nil {
		t.Fatalf("ls-files error: %v", err)
	}
	if !strings.Contains(result.Stdout, "hello.txt") {
		t.Errorf("expected 'hello.txt' in output, got %q", result.Stdout)
	}

	// Create an untracked file
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("new\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}

	// --others should show untracked
	// A bare --others lists ignored files too; only the
	// --exclude-standard form is native.
	if _, err := nativeLsFiles(context.Background(), dir, []string{"--others"}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("ls-files --others: want ErrUnsupported, got %v", err)
	}
	result, err = nativeLsFiles(context.Background(), dir, []string{"--others", "--exclude-standard"})
	if err != nil {
		t.Fatalf("ls-files --others error: %v", err)
	}
	if !strings.Contains(result.Stdout, "untracked.txt") {
		t.Errorf("expected 'untracked.txt' in --others output, got %q", result.Stdout)
	}

	// Modify tracked file and check --modified
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("modified\n"), 0644); err != nil {
		t.Fatalf("write: %v", err)
	}
	result, err = nativeLsFiles(context.Background(), dir, []string{"--modified"})
	if err != nil {
		t.Fatalf("ls-files --modified error: %v", err)
	}
	if !strings.Contains(result.Stdout, "hello.txt") {
		t.Errorf("expected 'hello.txt' in --modified output, got %q", result.Stdout)
	}
}

// Host git's blame format is not reproduced natively, so blame declines
// (callers fall back to host git); the typed Blame API is tested apart.
func TestNativeBlame(t *testing.T) {
	dir := setupTestRepo(t)
	if _, err := nativeBlame(context.Background(), dir, []string{"hello.txt"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("blame: want ErrUnsupported, got %v", err)
	}
}

// git documents that multiple -m options are concatenated as separate
// paragraphs. An agent writes `git commit -m SUBJECT -m BODY`; keeping only the
// last -m published a commit whose subject was the body (todo 8b821925).
func TestNativeCommit_MultipleMessagesAreParagraphs(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"two -m", []string{"-m", "subject line", "-m", "body paragraph"}, "subject line\n\nbody paragraph"},
		{"attached and long forms", []string{"-msubject line", "--message", "body one", "--message=body two"}, "subject line\n\nbody one\n\nbody two"},
		{"clustered -qm then -m", []string{"-qm", "subject line", "-m", "body paragraph"}, "subject line\n\nbody paragraph"},
		{"one -m", []string{"-m", "only subject"}, "only subject"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupTestRepo(t)
			if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte(tc.name+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := nativeAdd(context.Background(), dir, []string{"new.txt"}); err != nil {
				t.Fatal(err)
			}
			if _, err := nativeCommit(context.Background(), dir, tc.args); err != nil {
				t.Fatal(err)
			}
			repo, err := gogit.PlainOpen(dir)
			if err != nil {
				t.Fatal(err)
			}
			head, err := repo.Head()
			if err != nil {
				t.Fatal(err)
			}
			c, err := repo.CommitObject(head.Hash())
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimRight(c.Message, "\n"); got != tc.want {
				t.Fatalf("message = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCommitTreeMessageAndIdentity(t *testing.T) {
	dir := setupTestRepo(t)
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "Author", "GIT_AUTHOR_EMAIL": "author@example.invalid",
		"GIT_COMMITTER_NAME": "Committer", "GIT_COMMITTER_EMAIL": "committer@example.invalid",
		"GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-02T01:00:00+01:00",
	})
	head := checkoutRev(t, dir, "HEAD")
	args := []string{"commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "one", "-m", "two\n"}
	got := mustExec(t, dir, args...).Stdout
	body := mustExec(t, dir, "cat-file", "-p", strings.TrimSpace(got)).Stdout
	if !strings.HasSuffix(body, "\n\none\n\ntwo\n") ||
		!strings.Contains(body, "\nparent "+head+"\nauthor Author <author@example.invalid> 1767225600 +0000\n") ||
		!strings.Contains(body, "\ncommitter Committer <committer@example.invalid> 1767312000 +0100\n") {
		t.Fatalf("unexpected commit object: %q", body)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		want, err := plainGit(t, dir, args...)
		if err != nil || strings.TrimSpace(want) != strings.TrimSpace(got) {
			t.Fatalf("commit ID = %q, host = %q (%v)", got, want, err)
		}
	}
	if checkoutRev(t, dir, "HEAD") != head {
		t.Fatal("commit-tree changed HEAD")
	}
}
