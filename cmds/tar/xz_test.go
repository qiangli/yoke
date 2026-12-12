package tarcmd

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

// GNU tar's -J/--xz: create, list and extract, old-style "cJf", the long
// spelling, magic auto-detection on read, and a loud error for a non-xz
// archive given -J (Sprint 227: the build image extracts the pinned Zig
// .tar.xz with bashy's own tar).
func TestXZCreateListExtract(t *testing.T) {
	dir := t.TempDir()
	makeTree(t, dir)
	if _, errb, code := runTool(t, dir, nil, "-cJf", "a.txz", "src"); code != 0 {
		t.Fatalf("create -J: code=%d err=%q", code, errb)
	}
	f, err := os.Open(filepath.Join(dir, "a.txz"))
	if err != nil {
		t.Fatal(err)
	}
	xr, err := xz.NewReader(f)
	if err != nil {
		t.Fatalf("-J did not write xz: %v", err)
	}
	if _, err := tar.NewReader(xr).Next(); err != nil {
		t.Fatalf("not a tar inside xz: %v", err)
	}
	f.Close()
	for _, args := range [][]string{{"-tJf", "a.txz"}, {"--xz", "-tf", "a.txz"}, {"-tf", "a.txz"}, {"tJf", "a.txz"}} {
		out, errb, code := runTool(t, dir, nil, args...)
		if code != 0 || !strings.Contains(out, "src/a.txt\n") {
			t.Fatalf("tar %q: code=%d out=%q err=%q", args, code, out, errb)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "dest"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, errb, code := runTool(t, dir, nil, "-xJf", "a.txz", "-C", "dest"); code != 0 {
		t.Fatalf("extract -J: code=%d err=%q", code, errb)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "dest", "src", "sub", "b.txt")); err != nil || string(got) != "beta\n" {
		t.Fatalf("extracted b.txt = %q, %v", got, err)
	}
}

func TestXZRefusals(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "junk.txz"), []byte("not xz at all"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, errb, code := runTool(t, dir, nil, "-tJf", "junk.txz"); code != 1 || !strings.Contains(errb, "not in xz format") {
		t.Errorf("bad xz: code=%d err=%q", code, errb)
	}
	makeTree(t, dir)
	if _, errb, code := runTool(t, dir, nil, "-czJf", "a.t", "src"); code == 0 || !strings.Contains(errb, "Conflicting compression options") {
		t.Errorf("-z with -J: code=%d err=%q", code, errb)
	}
}
