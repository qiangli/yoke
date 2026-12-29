package osfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBoundJoinOrdinaryPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	fs := New(root, WithBoundOS())
	f, err := fs.Open("inside.txt")
	if err != nil {
		t.Fatalf("Open(inside.txt): %v", err)
	}
	f.Close()
	sub, err := fs.Chroot("sub")
	if err != nil {
		t.Fatalf("Chroot(sub): %v", err)
	}
	if want := filepath.Join(root, "sub"); sub.Root() != want {
		t.Fatalf("Chroot(sub).Root() = %q, want %q", sub.Root(), want)
	}
}

func TestBoundJoinFilesystemRoot(t *testing.T) {
	target := t.TempDir()
	target, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.VolumeName(target) + string(filepath.Separator)
	got, err := boundJoin(root, target[len(filepath.VolumeName(target)):])
	if err != nil {
		t.Fatalf("boundJoin(%q, %q): %v", root, target, err)
	}
	if got != target {
		t.Fatalf("boundJoin = %q, want %q", got, target)
	}
}
