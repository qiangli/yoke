package git

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func listGitObjects(t *testing.T, repoDir string) []string {
	t.Helper()
	var files []string
	objDir := filepath.Join(repoDir, ".git", "objects")
	err := filepath.WalkDir(objDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(objDir, path)
			if rerr != nil {
				return rerr
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func TestRefusedCommitLeavesObjectsAndIndexUntouched(t *testing.T) {
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	setupRepo := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if _, err := Init(InitOptions{Path: dir, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, dir, map[string]string{
			"first.txt":  "alpha\nbeta\ngamma\ndelta\n",
			"second.txt": "one\ntwo\nthree\nfour\n",
		}, "base")
		return dir
	}

	t.Run("editor_no_verify", func(t *testing.T) {
		dir := setupRepo(t)
		write(t, dir, "first.txt", "alpha\nbeta\ngamma\ndelta\nepsilon\n")
		if res, err := Exec(context.Background(), dir, []string{"add", "first.txt"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("add: %+v %v", res, err)
		}
		beforeObjs := listGitObjects(t, dir)
		beforeIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Exec(context.Background(), dir, []string{"commit", "--no-verify"})
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if got := listGitObjects(t, dir); !slices.Equal(got, beforeObjs) {
			t.Fatalf("refused commit wrote objects: before=%v after=%v", beforeObjs, got)
		}
		afterIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil || !bytes.Equal(beforeIdx, afterIdx) {
			t.Fatalf("refused commit changed .git/index")
		}
	})

	t.Run("staged_ambiguous_rename", func(t *testing.T) {
		dir := setupRepo(t)
		body, err := os.ReadFile(filepath.Join(dir, "second.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if res, err := Exec(context.Background(), dir, []string{"rm", "second.txt"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("rm: %+v %v", res, err)
		}
		write(t, dir, "renamed1.txt", string(body))
		write(t, dir, "renamed2.txt", string(body))
		if res, err := Exec(context.Background(), dir, []string{"add", "renamed1.txt", "renamed2.txt"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("add: %+v %v", res, err)
		}
		beforeObjs := listGitObjects(t, dir)
		beforeIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Exec(context.Background(), dir, []string{"commit", "-m", "ambiguous rename second"})
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if got := listGitObjects(t, dir); !slices.Equal(got, beforeObjs) {
			t.Fatalf("refused rename commit wrote objects: before=%v after=%v", beforeObjs, got)
		}
		afterIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil || !bytes.Equal(beforeIdx, afterIdx) {
			t.Fatalf("refused rename commit changed .git/index")
		}
	})

	t.Run("commit_all_with_dirty_blob_and_ambiguous_rename", func(t *testing.T) {
		dir := setupRepo(t)
		body, err := os.ReadFile(filepath.Join(dir, "second.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if res, err := Exec(context.Background(), dir, []string{"rm", "second.txt"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("rm: %+v %v", res, err)
		}
		write(t, dir, "renamed1.txt", string(body))
		write(t, dir, "renamed2.txt", string(body))
		if res, err := Exec(context.Background(), dir, []string{"add", "renamed1.txt", "renamed2.txt"}); err != nil || res.ExitCode != 0 {
			t.Fatalf("add: %+v %v", res, err)
		}
		write(t, dir, "first.txt", "modified unstaged content\n")
		beforeObjs := listGitObjects(t, dir)
		beforeIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Exec(context.Background(), dir, []string{"commit", "-a", "-m", "edit and ambiguous rename"})
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if got := listGitObjects(t, dir); !slices.Equal(got, beforeObjs) {
			t.Fatalf("refused commit -a wrote objects: before=%v after=%v", beforeObjs, got)
		}
		afterIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil || !bytes.Equal(beforeIdx, afterIdx) {
			t.Fatalf("refused commit -a changed .git/index")
		}
	})

	t.Run("commit_only_path_with_custom_diff_attr", func(t *testing.T) {
		dir := setupRepo(t)
		write(t, dir, ".gitattributes", "first.txt diff=custom\n")
		write(t, dir, "first.txt", "modified for pathspec commit\n")
		beforeObjs := listGitObjects(t, dir)
		beforeIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = Exec(context.Background(), dir, []string{"commit", "-m", "pathspec", "first.txt"})
		if !errors.Is(err, ErrUnsupported) {
			t.Fatalf("got err=%v, want ErrUnsupported", err)
		}
		if got := listGitObjects(t, dir); !slices.Equal(got, beforeObjs) {
			t.Fatalf("refused pathspec commit wrote objects: before=%v after=%v", beforeObjs, got)
		}
		afterIdx, err := os.ReadFile(filepath.Join(dir, ".git", "index"))
		if err != nil || !bytes.Equal(beforeIdx, afterIdx) {
			t.Fatalf("refused pathspec commit changed .git/index")
		}
	})
}
