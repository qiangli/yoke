package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSavedIndexContent(t *testing.T) {
	root, worker, run, store := saveRunFixture(t)
	saveGit(t, root, "remote", "remove", "origin")
	saveGit(t, worker, "add", "work.txt")
	if err := os.WriteFile(filepath.Join(worker, "work.txt"), []byte("later\n"), 0644); err != nil {
		t.Fatal(err)
	}
	where, err := saveRunWork(run)
	if err != nil || !strings.Contains(where, ".bundle") {
		t.Fatalf("missing staged work: %s %v", where, err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	saveGit(t, root, "clone", "-q", filepath.Join(store, "reaped", "demo-3.bundle"), restored)
	if got := saveGit(t, restored, "show", "origin/weave-index:work.txt"); got != "unstaged work\n" {
		t.Fatal("incorrect staged contents")
	}
}
