package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func storeBlobBytes(t *testing.T, repo *gogit.Repository, data []byte) plumbing.Hash {
	t.Helper()
	eo := repo.Storer.NewEncodedObject()
	eo.SetType(plumbing.BlobObject)
	eo.SetSize(int64(len(data)))
	w, err := eo.Writer()
	if err != nil {
		t.Fatalf("blob writer: %v", err)
	}
	if _, err := w.Write(data); err != nil {
		w.Close()
		t.Fatalf("blob write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("blob close: %v", err)
	}
	h, err := repo.Storer.SetEncodedObject(eo)
	if err != nil {
		t.Fatalf("set blob: %v", err)
	}
	return h
}

func assertHostStatusParity(t *testing.T, dir string, wantPorcelain string) {
	t.Helper()
	res, err := Exec(context.Background(), dir, []string{"status", "--porcelain"})
	if err != nil {
		t.Fatalf("native status --porcelain: %v", err)
	}
	if res.Stdout != wantPorcelain {
		t.Fatalf("native status --porcelain = %q, want %q", res.Stdout, wantPorcelain)
	}
	if _, lookErr := osexec.LookPath("git"); lookErr == nil {
		cmd := osexec.Command("git", "status", "--porcelain")
		cmd.Dir = dir
		out, herr := cmd.CombinedOutput()
		if herr != nil {
			t.Fatalf("host git status --porcelain: %v\n%s", herr, out)
		}
		if string(out) != wantPorcelain {
			t.Fatalf("host git status --porcelain = %q, native/expected = %q", string(out), wantPorcelain)
		}
	}
}

func TestStatus_IndexVsHead_StagedAddAndIgnoredPath(t *testing.T) {
	dir := t.TempDir()
	if _, err := Init(InitOptions{Path: dir}); err != nil {
		t.Fatalf("init: %v", err)
	}
	pwrite(t, filepath.Join(dir, ".gitignore"), "__pycache__/\n*.pyc\n")
	pwrite(t, filepath.Join(dir, "README.md"), "hello\n")
	if _, err := Add(AddOptions{RepoPath: dir, All: true}); err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := Commit(CommitOptions{
		RepoPath:    dir,
		Message:     "init without pyc",
		AuthorName:  "Test",
		AuthorEmail: "test@example.com",
	}); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Inject an ignored path into the index that HEAD does not have, with
	// matching bytes on disk (the exact index-vs-HEAD divergence shape).
	const pycRel = "tests/field-loop-e2e/__pycache__/run.cpython-315.pyc"
	pycDisk := filepath.Join(dir, filepath.FromSlash(pycRel))
	pycBody := []byte("compiled-pyc-bytes\n")
	if err := os.MkdirAll(filepath.Dir(pycDisk), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pycDisk, pycBody, 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(pycDisk)
	if err != nil {
		t.Fatal(err)
	}

	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	blobHash := storeBlobBytes(t, repo, pycBody)
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	idx.Entries = append(idx.Entries, &index.Entry{
		Name:       pycRel,
		Hash:       blobHash,
		Mode:       filemode.Regular,
		Size:       uint32(len(pycBody)),
		CreatedAt:  fi.ModTime(),
		ModifiedAt: fi.ModTime(),
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}

	// 1. File present on disk matching index, absent from HEAD -> "A  <path>".
	assertHostStatusParity(t, dir, "A  "+pycRel+"\n")

	_, entries, err := Status(dir)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(entries) != 1 || entries[0].File != pycRel || !entries[0].Staged || entries[0].Status != "A " {
		t.Fatalf("Status entries = %+v, want single staged A for %s", entries, pycRel)
	}
	rp, err := RevParse(RevParseOptions{RepoPath: dir})
	if err != nil {
		t.Fatalf("RevParse: %v", err)
	}
	if !rp.Dirty {
		t.Fatalf("RevParse.Dirty = false, want true when index lists a path HEAD lacks")
	}

	// 2. Remove the file from disk (like copying the tree without __pycache__):
	// index has it, HEAD and worktree do not -> "AD <path>".
	if err := os.Remove(pycDisk); err != nil {
		t.Fatal(err)
	}
	assertHostStatusParity(t, dir, "AD "+pycRel+"\n")

	_, entries, err = Status(dir)
	if err != nil {
		t.Fatalf("Status after disk delete: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("Status entries = %+v, want 2 rows (staged A + unstaged D)", entries)
	}
}

func TestStatus_IndexVsHead_StagedDeleteIgnoredOnDisk(t *testing.T) {
	dir := t.TempDir()
	const pycRel = "tests/field-loop-e2e/__pycache__/run.cpython-315.pyc"
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, ".gitignore"), "__pycache__/\n*.pyc\n")
	pwrite(t, filepath.Join(dir, filepath.FromSlash(pycRel)), "bytecode\n")
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(".gitignore"); err != nil {
		t.Fatal(err)
	}
	// Force-stage the ignored .pyc into the initial commit (mirroring a repo
	// that previously tracked a .pyc alongside .gitignore).
	pycDisk := filepath.Join(dir, filepath.FromSlash(pycRel))
	fi, err := os.Stat(pycDisk)
	if err != nil {
		t.Fatal(err)
	}
	h := storeBlobBytes(t, repo, []byte("bytecode\n"))
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	idx.Entries = append(idx.Entries, &index.Entry{
		Name:       pycRel,
		Hash:       h,
		Mode:       filemode.Regular,
		Size:       uint32(fi.Size()),
		CreatedAt:  fi.ModTime(),
		ModifiedAt: fi.ModTime(),
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("track pyc", &gogit.CommitOptions{
		Author: &object.Signature{Name: "Test", Email: "t@example.com", When: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}

	// Remove from index only (`git rm --cached`), keeping the ignored file on disk.
	idx, err = repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	kept := idx.Entries[:0]
	for _, e := range idx.Entries {
		if e.Name != pycRel {
			kept = append(kept, e)
		}
	}
	idx.Entries = kept
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}

	// HEAD has pycRel, index does not, disk file is git-ignored -> "D  <path>" only (no "??").
	assertHostStatusParity(t, dir, "D  "+pycRel+"\n")

	_, entries, err := Status(dir)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(entries) != 1 || entries[0].File != pycRel || !entries[0].Staged || entries[0].Status != " D" {
		t.Fatalf("Status entries = %+v, want single staged delete for %s", entries, pycRel)
	}
}

func TestStatus_IndexVsHead_SkipWorktreeAndDeprecatedMode(t *testing.T) {
	dir := setupTestRepo(t)
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Legacy 0100664 mode on an unchanged entry must read clean in both
	// porcelain status, typed Status, and RevParse.
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range idx.Entries {
		if e.Name == "hello.txt" {
			e.Mode = filemode.Deprecated
		}
	}
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	assertHostStatusParity(t, dir, "")
	if _, entries, err := Status(dir); err != nil || entries != nil {
		t.Fatalf("Status with 0100664 matching HEAD: entries=%+v err=%v, want clean", entries, err)
	}
	if rp, err := RevParse(RevParseOptions{RepoPath: dir}); err != nil || rp.Dirty {
		t.Fatalf("RevParse with 0100664 matching HEAD: rp=%+v err=%v, want clean", rp, err)
	}

	// 2. SkipWorktree on a nested entry causes go-git's mindex to skip the
	// ancestor directory in DiffTree(HEAD, index). Ensure porcelain status
	// declines loudly (ErrUnsupported) rather than falsely printing clean,
	// and typed Status / RevParse still report the staged index-vs-HEAD add!
	extraBlob := storeBlobBytes(t, repo, []byte("staged-under-skip\n"))
	idx, err = repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range idx.Entries {
		e.Mode = filemode.Regular
	}
	idx.Entries = append(idx.Entries, &index.Entry{
		Name:         "deep/sub/staged.txt",
		Hash:         extraBlob,
		Mode:         filemode.Regular,
		SkipWorktree: true,
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}

	if _, err := Exec(context.Background(), dir, []string{"status", "--porcelain"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("native status --porcelain with SkipWorktree: err=%v, want ErrUnsupported", err)
	}
	_, entries, err := Status(dir)
	if err != nil {
		t.Fatalf("Status with SkipWorktree staged add: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("Status falsely reported clean when index differs from HEAD under SkipWorktree")
	}
	rp, err := RevParse(RevParseOptions{RepoPath: dir})
	if err != nil {
		t.Fatalf("RevParse with SkipWorktree staged add: %v", err)
	}
	if !rp.Dirty {
		t.Fatalf("RevParse.Dirty = false, want true when index differs from HEAD under SkipWorktree")
	}
}

func TestStatus_DirtySubmoduleOnly(t *testing.T) {
	top := setupSuperproject(t)
	repo, err := gogit.PlainOpen(top)
	if err != nil {
		t.Fatal(err)
	}
	// Re-pin gitlink to submodule HEAD so superproject's raw go-git Status is clean.
	sub, err := gogit.PlainOpen(filepath.Join(top, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	head, err := sub.Head()
	if err != nil {
		t.Fatal(err)
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range idx.Entries {
		if e.Name == "sub" {
			e.Hash = head.Hash()
		}
	}
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	commitAll(t, repo, "sync submodule pin")

	// Dirty only a tracked file inside the submodule.
	if err := os.WriteFile(filepath.Join(top, "sub", "a"), []byte("edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, entries, err := Status(top)
	if err != nil {
		t.Fatalf("Status(top): %v", err)
	}
	if len(entries) != 1 || entries[0].File != "sub" || entries[0].Staged || entries[0].Status != " M" {
		t.Fatalf("Status(top) = %+v, want [{File:sub Status:\" M\" Staged:false}]", entries)
	}
	rp, err := RevParse(RevParseOptions{RepoPath: top})
	if err != nil {
		t.Fatalf("RevParse(top): %v", err)
	}
	if !rp.Dirty {
		t.Fatalf("RevParse(top).Dirty = false, want true when submodule has dirty tracked content")
	}
}

func TestStatus_TypechangeParity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink typechange test")
	}
	dir := setupTestRepo(t)
	pwrite(t, filepath.Join(dir, "target.txt"), "hello world\n")
	if _, err := Add(AddOptions{RepoPath: dir, Path: "target.txt"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Commit(CommitOptions{
		RepoPath:    dir,
		Message:     "add target",
		AuthorName:  "Test",
		AuthorEmail: "t@example.com",
	}); err != nil {
		t.Fatal(err)
	}

	// Replace regular file hello.txt with a symlink on disk (worktree typechange).
	helloPath := filepath.Join(dir, "hello.txt")
	if err := os.Remove(helloPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.txt", helloPath); err != nil {
		t.Fatal(err)
	}

	assertHostStatusParity(t, dir, " T hello.txt\n")

	lsMod, err := Exec(context.Background(), dir, []string{"ls-files", "-m"})
	if err != nil {
		t.Fatalf("ls-files -m on symlink typechange: %v", err)
	}
	if lsMod.Stdout != "hello.txt\n" {
		t.Fatalf("ls-files -m = %q, want %q", lsMod.Stdout, "hello.txt\n")
	}

	_, entries, err := Status(dir)
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if len(entries) != 1 || entries[0].File != "hello.txt" || entries[0].Staged || entries[0].Status != " T" {
		t.Fatalf("Status entries = %+v, want unstaged typechange ' T'", entries)
	}

	// Stage the symlink in the index (index-vs-HEAD typechange).
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("hello.txt"); err != nil {
		t.Fatal(err)
	}
	assertHostStatusParity(t, dir, "T  hello.txt\n")

	diffNames, err := Exec(context.Background(), dir, []string{"diff", "--cached", "--diff-filter=T", "--name-only"})
	if err != nil {
		t.Fatalf("diff --cached --diff-filter=T --name-only: %v", err)
	}
	if diffNames.Stdout != "hello.txt\n" {
		t.Fatalf("diff --cached --diff-filter=T --name-only = %q, want %q", diffNames.Stdout, "hello.txt\n")
	}
}

func TestClone_DeletedTrackedPycNotResurrectedInWorktreeOrIndex(t *testing.T) {
	const pycRel = "tests/field-loop-e2e/__pycache__/run.cpython-315.pyc"
	const runnerRel = "tests/field-loop-e2e/run.py"

	origin := t.TempDir()
	repo, err := gogit.PlainInitWithOptions(origin, &gogit.PlainInitOptions{
		InitOptions: gogit.InitOptions{DefaultBranch: plumbing.NewBranchReferenceName("main")},
		Bare:        false,
	})
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	sig := &object.Signature{Name: "Test", Email: "t@example.com", When: time.Unix(1700000000, 0)}

	// Commit 1: tracks both run.py and __pycache__/run.cpython-315.pyc.
	pwrite(t, filepath.Join(origin, filepath.FromSlash(runnerRel)), "print('ok')\n")
	pwrite(t, filepath.Join(origin, filepath.FromSlash(pycRel)), "old-pyc-data\n")
	if _, err := wt.Add(runnerRel); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add(pycRel); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("track pyc", &gogit.CommitOptions{Author: sig, Committer: sig}); err != nil {
		t.Fatal(err)
	}

	// Commit 2 (parent of tip): deletes the tracked .pyc and ignores __pycache__/*.pyc.
	if _, err := wt.Remove(pycRel); err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(origin, ".gitignore"), "__pycache__/\n*.pyc\n")
	if _, err := wt.Add(".gitignore"); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Commit("delete tracked pyc and ignore __pycache__", &gogit.CommitOptions{Author: sig, Committer: sig}); err != nil {
		t.Fatal(err)
	}

	// Commit 3 (tip): advances main one more commit.
	pwrite(t, filepath.Join(origin, "README.md"), "dist preflight\n")
	if _, err := wt.Add("README.md"); err != nil {
		t.Fatal(err)
	}
	tip, err := wt.Commit("advance main", &gogit.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}

	// Clone and run the dist preflight checkout sequence:
	// clone -> detached checkout at <tip> -> checkout -b dist.
	dst := filepath.Join(t.TempDir(), "clone")
	if _, err := Clone(CloneOptions{URL: origin, Path: dst}); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if _, err := Exec(context.Background(), dst, []string{"checkout", tip.String()}); err != nil {
		t.Fatalf("checkout <tip>: %v", err)
	}
	if _, err := Exec(context.Background(), dst, []string{"checkout", "-b", "dist"}); err != nil {
		t.Fatalf("checkout -b dist: %v", err)
	}

	if _, err := os.Stat(filepath.Join(dst, filepath.FromSlash(pycRel))); !os.IsNotExist(err) {
		t.Fatalf("deleted file %s exists in cloned worktree (err=%v)", pycRel, err)
	}

	lsFilesRes, err := Exec(context.Background(), dst, []string{"ls-files", pycRel})
	if err != nil {
		t.Fatalf("native ls-files PATH: %v", err)
	}
	if lsFilesRes.Stdout != "" {
		t.Fatalf("ls-files %s = %q, want empty", pycRel, lsFilesRes.Stdout)
	}

	lsTreeRes, err := Exec(context.Background(), dst, []string{"ls-tree", "-r", "--name-only", "HEAD", "tests/field-loop-e2e"})
	if err != nil {
		t.Fatalf("native ls-tree -r --name-only HEAD PATH: %v", err)
	}
	if lsTreeRes.Stdout != runnerRel+"\n" {
		t.Fatalf("ls-tree -r --name-only HEAD tests/field-loop-e2e = %q, want %q", lsTreeRes.Stdout, runnerRel+"\n")
	}

	assertHostStatusParity(t, dst, "")
	if _, entries, err := Status(dst); err != nil || entries != nil {
		t.Fatalf("Status(dst): entries=%+v err=%v, want clean", entries, err)
	}
}

func TestNativeLsFiles_PathFilteringAndParity(t *testing.T) {
	_, err := osexec.LookPath("git")
	hasHostGit := err == nil

	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, ".gitignore"), "*.pyc\n")
	pwrite(t, filepath.Join(dir, "a.txt"), "a\n")
	pwrite(t, filepath.Join(dir, "sub", "b.txt"), "b\n")
	pwrite(t, filepath.Join(dir, "sub", "gone.txt"), "gone\n")
	pwrite(t, filepath.Join(dir, "sub", "nested", "c.txt"), "c\n")
	pwrite(t, filepath.Join(dir, "other", "d.txt"), "d\n")
	pwrite(t, filepath.Join(dir, "with space.txt"), "s\n")
	pwrite(t, filepath.Join(dir, "caf\u00e9.txt"), "cafe\n")

	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		".gitignore", "a.txt", "sub/b.txt", "sub/gone.txt",
		"sub/nested/c.txt", "other/d.txt", "with space.txt", "caf\u00e9.txt",
	} {
		if _, err := wt.Add(p); err != nil {
			t.Fatalf("add %s: %v", p, err)
		}
	}
	sig := &object.Signature{Name: "Test", Email: "t@example.com", When: time.Unix(1700000000, 0)}
	if _, err := wt.Commit("seed", &gogit.CommitOptions{Author: sig, Committer: sig}); err != nil {
		t.Fatal(err)
	}

	// Modify sub/b.txt, delete sub/gone.txt, add untracked + ignored files.
	pwrite(t, filepath.Join(dir, "sub", "b.txt"), "b-modified\n")
	if err := os.Remove(filepath.Join(dir, "sub", "gone.txt")); err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, "sub", "untracked.txt"), "u\n")
	pwrite(t, filepath.Join(dir, "root_untracked.txt"), "ru\n")
	pwrite(t, filepath.Join(dir, "sub", "ignored.pyc"), "pyc\n")

	subCwd := filepath.Join(dir, "sub")
	cases := []struct {
		cwd  string
		args []string
		want string
	}{
		{dir, []string{"a.txt"}, "a.txt\n"},
		{dir, []string{"a.txt/"}, ""},
		{dir, []string{"sub"}, "sub/b.txt\nsub/gone.txt\nsub/nested/c.txt\n"},
		{dir, []string{"sub/"}, "sub/b.txt\nsub/gone.txt\nsub/nested/c.txt\n"},
		{dir, []string{"sub/nested"}, "sub/nested/c.txt\n"},
		{dir, []string{"nonexistent"}, ""},
		{dir, []string{"other", "a.txt", "sub/nested", "a.txt"}, "a.txt\nother/d.txt\nsub/nested/c.txt\n"},
		{dir, []string{"--", "with space.txt"}, "with space.txt\n"},
		{dir, []string{"caf\u00e9.txt"}, "\"caf\\303\\251.txt\"\n"},
		{dir, []string{"-z", "caf\u00e9.txt"}, "caf\u00e9.txt\x00"},
		{dir, []string{"-m", "sub"}, "sub/b.txt\nsub/gone.txt\n"},
		{dir, []string{"-m", "a.txt"}, ""},
		{dir, []string{"-d", "sub"}, "sub/gone.txt\n"},
		{dir, []string{"-d", "sub/gone.txt"}, "sub/gone.txt\n"},
		{dir, []string{"-o", "--exclude-standard", "sub"}, "sub/untracked.txt\n"},
		{dir, []string{"-z", "sub/nested"}, "sub/nested/c.txt\x00"},
		{subCwd, nil, "b.txt\ngone.txt\nnested/c.txt\n"},
		{subCwd, []string{"--full-name"}, "sub/b.txt\nsub/gone.txt\nsub/nested/c.txt\n"},
		{subCwd, []string{"nested"}, "nested/c.txt\n"},
		{subCwd, []string{"nested/"}, "nested/c.txt\n"},
		{subCwd, []string{"../a.txt"}, "../a.txt\n"},
		{subCwd, []string{"--full-name", "../a.txt"}, "a.txt\n"},
		{subCwd, []string{"-d", "gone.txt"}, "gone.txt\n"},
		{subCwd, []string{"-o", "--exclude-standard"}, "untracked.txt\n"},
	}

	for _, tc := range cases {
		res, err := Exec(context.Background(), tc.cwd, append([]string{"ls-files"}, tc.args...))
		if err != nil {
			t.Fatalf("native ls-files %v in %s: %v", tc.args, tc.cwd, err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("native ls-files %v exit=%d stderr=%q", tc.args, res.ExitCode, res.Stderr)
		}
		if res.Stdout != tc.want {
			t.Errorf("native ls-files %v in %s:\ngot:  %q\nwant: %q", tc.args, tc.cwd, res.Stdout, tc.want)
		}
		if hasHostGit {
			cmd := osexec.Command("git", append([]string{"ls-files"}, tc.args...)...)
			cmd.Dir = tc.cwd
			out, herr := cmd.CombinedOutput()
			if herr != nil {
				t.Fatalf("host git ls-files %v in %s: %v\n%s", tc.args, tc.cwd, herr, out)
			}
			if string(out) != res.Stdout {
				t.Errorf("host parity mismatch for ls-files %v in %s:\nnative: %q\nhost:   %q", tc.args, tc.cwd, res.Stdout, string(out))
			}
		}
	}

	// Stage output with path filter and subdir parity.
	for _, tc := range []struct {
		cwd  string
		args []string
	}{
		{dir, []string{"-s", "sub/nested"}},
		{subCwd, []string{"-s", "nested"}},
		{subCwd, []string{"-s", "--full-name", "nested"}},
	} {
		res, err := Exec(context.Background(), tc.cwd, append([]string{"ls-files"}, tc.args...))
		if err != nil {
			t.Fatalf("native ls-files %v: %v", tc.args, err)
		}
		if hasHostGit {
			cmd := osexec.Command("git", append([]string{"ls-files"}, tc.args...)...)
			cmd.Dir = tc.cwd
			out, herr := cmd.CombinedOutput()
			if herr != nil {
				t.Fatalf("host git ls-files %v: %v\n%s", tc.args, herr, out)
			}
			if string(out) != res.Stdout {
				t.Errorf("host parity mismatch for ls-files %v:\nnative: %q\nhost:   %q", tc.args, res.Stdout, string(out))
			}
		}
	}

	// Wildcard/magic pathspecs and paths outside the repository must decline loudly.
	for _, bad := range [][]string{
		{"*.txt"},
		{":(exclude)sub"},
		{"../outside"},
		{"--unknown-flag"},
	} {
		if _, err := Exec(context.Background(), dir, append([]string{"ls-files"}, bad...)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("ls-files %v: err=%v, want ErrUnsupported", bad, err)
		}
	}
}

func TestNativeLsTree_FlagsPathsAndParity(t *testing.T) {
	_, err := osexec.LookPath("git")
	hasHostGit := err == nil

	dir := t.TempDir()
	repo, err := gogit.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	pwrite(t, filepath.Join(dir, "a.txt"), "alpha\n")
	pwrite(t, filepath.Join(dir, "sub", "b.txt"), "bravo\n")
	pwrite(t, filepath.Join(dir, "sub", "nested", "c.txt"), "charlie\n")
	pwrite(t, filepath.Join(dir, "other", "d.txt"), "delta\n")
	pwrite(t, filepath.Join(dir, "with space.txt"), "space\n")
	pwrite(t, filepath.Join(dir, "caf\u00e9.txt"), "cafe\n")

	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		"a.txt", "sub/b.txt", "sub/nested/c.txt",
		"other/d.txt", "with space.txt", "caf\u00e9.txt",
	} {
		if _, err := wt.Add(p); err != nil {
			t.Fatalf("add %s: %v", p, err)
		}
	}
	// Include a gitlink entry (160000 commit) to verify "commit" type and "-" size under -l.
	subPin := plumbing.NewHash("1111111111111111111111111111111111111111")
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	idx.Entries = append(idx.Entries, &index.Entry{
		Name: "vendor/mod",
		Mode: filemode.Submodule,
		Hash: subPin,
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}

	sig := &object.Signature{Name: "Test", Email: "t@example.com", When: time.Unix(1700000000, 0)}
	commitHash, err := wt.Commit("seed tree", &gogit.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatal(err)
	}
	commitObj, err := repo.CommitObject(commitHash)
	if err != nil {
		t.Fatal(err)
	}
	rootTreeHash := commitObj.TreeHash.String()

	// Create an annotated tag pointing to HEAD so tag peeling is exercised.
	if _, err := repo.CreateTag("v1.0", commitHash, &gogit.CreateTagOptions{
		Tagger:  sig,
		Message: "release v1.0",
	}); err != nil {
		t.Fatal(err)
	}

	// Direct behavioral assertions (run even when host git is absent).
	directCases := []struct {
		cwd  string
		args []string
		want string
	}{
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "sub"},
			"sub/b.txt\nsub/nested/c.txt\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "sub/"},
			"sub/b.txt\nsub/nested/c.txt\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "sub/nested/c.txt"},
			"sub/nested/c.txt\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "nonexistent"},
			"",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "other", "a.txt", "other"},
			"a.txt\nother/d.txt\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD", "a.txt/"},
			"",
		},
		{
			dir,
			[]string{"--name-only", "HEAD", "sub"},
			"sub\n",
		},
		{
			dir,
			[]string{"--name-only", "HEAD", "sub/"},
			"sub/b.txt\nsub/nested\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "HEAD:sub"},
			"b.txt\nnested/c.txt\n",
		},
		{
			dir,
			[]string{"-r", "--name-only", "v1.0", "vendor"},
			"vendor/mod\n",
		},
	}
	for _, tc := range directCases {
		res, err := Exec(context.Background(), tc.cwd, append([]string{"ls-tree"}, tc.args...))
		if err != nil {
			t.Fatalf("native ls-tree %v: %v", tc.args, err)
		}
		if res.ExitCode != 0 || res.Stdout != tc.want {
			t.Errorf("native ls-tree %v: exit=%d stdout=%q, want %q", tc.args, res.ExitCode, res.Stdout, tc.want)
		}
	}

	// Verify `ls-tree -r HEAD` without `-t` never emits 040000 tree rows,
	// while `ls-tree -r -t HEAD` does, and gitlinks render as "160000 commit".
	recRes, err := Exec(context.Background(), dir, []string{"ls-tree", "-r", "HEAD"})
	if err != nil {
		t.Fatalf("ls-tree -r HEAD: %v", err)
	}
	if strings.Contains(recRes.Stdout, "040000 tree") {
		t.Fatalf("ls-tree -r HEAD emitted tree entries without -t:\n%s", recRes.Stdout)
	}
	if !strings.Contains(recRes.Stdout, fmt.Sprintf("160000 commit %s\tvendor/mod\n", subPin)) {
		t.Fatalf("ls-tree -r HEAD missing gitlink commit entry:\n%s", recRes.Stdout)
	}

	subCwd := filepath.Join(dir, "sub")
	nestedCwd := filepath.Join(dir, "sub", "nested")

	// Byte-for-byte parity matrix against host git across flags, paths, and subdirectories.
	parityMatrix := []struct {
		cwd  string
		args []string
	}{
		{dir, []string{"HEAD"}},
		{dir, []string{"-r", "HEAD"}},
		{dir, []string{"-r", "--name-only", "HEAD"}},
		{dir, []string{"-r", "--name-status", "HEAD", "sub"}},
		{dir, []string{"-r", "--name-only", "HEAD", "sub"}},
		{dir, []string{"-r", "--name-only", "HEAD", "sub/"}},
		{dir, []string{"-r", "--name-only", "HEAD", "--", "sub"}},
		{dir, []string{"HEAD", "--name-only", "sub"}},
		{dir, []string{"HEAD", "sub"}},
		{dir, []string{"HEAD", "sub/"}},
		{dir, []string{"HEAD", "a.txt"}},
		{dir, []string{"HEAD", "a.txt/"}},
		{dir, []string{"-r", "HEAD", "a.txt/"}},
		{dir, []string{"HEAD", "."}},
		{dir, []string{"-r", "HEAD", "."}},
		{dir, []string{"-t", "-r", "HEAD", "."}},
		{dir, []string{"-rt", "HEAD", "sub"}},
		{dir, []string{"-rt", "HEAD", "sub/"}},
		{dir, []string{"-d", "HEAD"}},
		{dir, []string{"-d", "HEAD", "sub"}},
		{dir, []string{"-d", "HEAD", "sub/"}},
		{dir, []string{"-d", "-r", "HEAD"}},
		{dir, []string{"-dr", "HEAD", "sub"}},
		{dir, []string{"-dr", "HEAD", "sub/"}},
		{dir, []string{"-d", "HEAD", "vendor/mod"}},
		{dir, []string{"HEAD", "vendor/mod/"}},
		{dir, []string{"-r", "HEAD", "vendor/mod/"}},
		{dir, []string{"-l", "HEAD"}},
		{dir, []string{"-rl", "HEAD"}},
		{dir, []string{"--object-only", "-r", "HEAD", "sub"}},
		{dir, []string{"-z", "-r", "--name-only", "HEAD"}},
		{dir, []string{"-z", "HEAD"}},
		{dir, []string{"HEAD:sub"}},
		{dir, []string{"-r", "--name-only", "HEAD:sub"}},
		{dir, []string{"v1.0", "sub"}},
		{dir, []string{rootTreeHash, "sub"}},
		{dir, []string{rootTreeHash[:7], "sub"}},
		{subCwd, []string{"HEAD"}},
		{subCwd, []string{"--full-name", "HEAD"}},
		{subCwd, []string{"--full-tree", "HEAD"}},
		{subCwd, []string{"-r", "--name-only", "HEAD"}},
		{subCwd, []string{"-r", "--name-only", "HEAD", "nested"}},
		{subCwd, []string{"-r", "--name-only", "HEAD", "../other"}},
		{subCwd, []string{"--full-name", "-r", "--name-only", "HEAD", "../other"}},
		{subCwd, []string{"-t", "-r", "HEAD"}},
		{subCwd, []string{"-t", "-r", "HEAD", "."}},
		{subCwd, []string{"-d", "HEAD"}},
		{subCwd, []string{"-d", "-r", "HEAD"}},
		{nestedCwd, []string{"HEAD", ".."}},
		{nestedCwd, []string{"-t", "-r", "HEAD", ".."}},
	}

	for _, tc := range parityMatrix {
		res, err := Exec(context.Background(), tc.cwd, append([]string{"ls-tree"}, tc.args...))
		if err != nil {
			t.Fatalf("native ls-tree %v in %s: %v", tc.args, tc.cwd, err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("native ls-tree %v in %s exit=%d stderr=%q", tc.args, tc.cwd, res.ExitCode, res.Stderr)
		}
		if hasHostGit {
			cmd := osexec.Command("git", append([]string{"ls-tree"}, tc.args...)...)
			cmd.Dir = tc.cwd
			out, herr := cmd.CombinedOutput()
			if herr != nil {
				t.Fatalf("host git ls-tree %v in %s: %v\n%s", tc.args, tc.cwd, herr, out)
			}
			if string(out) != res.Stdout {
				t.Errorf("host parity mismatch for ls-tree %v in %s:\nnative:\n%q\nhost:\n%q", tc.args, tc.cwd, res.Stdout, string(out))
			}
		}
	}

	// Fatal error parity (exit code 128).
	for _, badObj := range []struct {
		arg        string
		wantStderr string
	}{
		{"HEAD:a.txt", "fatal: not a tree object\n"},
		{"HEAD:missing", "fatal: Not a valid object name HEAD:missing\n"},
		{"no-such-ref", "fatal: Not a valid object name no-such-ref\n"},
	} {
		res, err := Exec(context.Background(), dir, []string{"ls-tree", badObj.arg})
		if err != nil {
			t.Fatalf("ls-tree %s: unexpected error %v", badObj.arg, err)
		}
		if res.ExitCode != 128 || res.Stderr != badObj.wantStderr {
			t.Errorf("ls-tree %s: exit=%d stderr=%q, want 128 %q", badObj.arg, res.ExitCode, res.Stderr, badObj.wantStderr)
		}
	}

	// Unsupported flags/pathspecs decline with ErrUnsupported.
	for _, unsupported := range [][]string{
		{},
		{"-r"},
		{"--name-only", "-l", "HEAD"},
		{"--name-only", "--object-only", "HEAD"},
		{"-r", "HEAD", "*.txt"},
		{"HEAD", "../outside"},
		{"--unknown", "HEAD"},
	} {
		if _, err := Exec(context.Background(), dir, append([]string{"ls-tree"}, unsupported...)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("ls-tree %v: err=%v, want ErrUnsupported", unsupported, err)
		}
	}
}
