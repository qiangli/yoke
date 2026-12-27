package git

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestConfiguredWorktreeProtectsFiles(t *testing.T) {
	for _, cfg := range []string{"[core]\nworktree = ../../other\n", "[extensions]\nworktreeConfig = true\n"} {
		root := t.TempDir()
		hostGit(t, root, "init", "-q")
		f, err := os.OpenFile(filepath.Join(root, ".git/config"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.WriteString(cfg)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		write(t, root, ".git/config.worktree", "[core]\nworktree = ../../other\n")
		write(t, root, "sub/precious", "keep")
		res, err := Exec(context.Background(), filepath.Join(root, "sub"), []string{"clean", "-fd"})
		if err == nil && res.ExitCode == 0 {
			t.Error("clean accepted redirected worktree")
		}
		if _, err := os.Stat(filepath.Join(root, "sub/precious")); err != nil {
			t.Error(err)
		}
	}
}

func TestIncludedWorktreeProtectsFiles(t *testing.T) {
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	write(t, dir, ".git/local-settings", "[core]\nworktree = ../../different\n")
	hostGit(t, dir, "config", "include.path", "local-settings")
	write(t, dir, "tracked", "original")
	res, e := Exec(context.Background(), dir, []string{"status", "--porcelain"})
	if e == nil && res.ExitCode == 0 {
		t.Fatalf("status used wrong tree: %s", res.Stdout)
	}
}
