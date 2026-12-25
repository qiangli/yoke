package src

import (
	"os"
	"path/filepath"
	"testing"

	ygit "github.com/qiangli/yoke/git"
)

// A failed replay leaves nothing of its patch behind and keeps ignored files,
// also in a folder that the patch made.
func TestDiscardReplayKeepsIgnoredFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(name string) {
		t.Helper()
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(".env\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ygit.Init(ygit.InitOptions{Path: dir}); err != nil {
		t.Fatal(err)
	}
	put(".gitignore")
	if err := stageAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := commitAll(dir, "one", "t", "t@t"); err != nil {
		t.Fatal(err)
	}
	sha, err := ygit.ResolveCommit(dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env", "new/.env", "new/patch", "patch"} {
		put(name)
	}
	discardReplay(dir, sha)
	for name, kept := range map[string]bool{".gitignore": true, ".env": true, "new/.env": true, "new/patch": false, "patch": false} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != kept {
			t.Errorf("%s: kept = %v, want %v", name, err == nil, kept)
		}
	}
}
