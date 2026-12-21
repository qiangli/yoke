package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
)

// REV:PATH resolves the object at PATH, never REV itself (Sprint 227: the
// old answer for HEAD:<submodule> was HEAD's own commit).
func TestNativeRevParseRevPathResolvesThePath(t *testing.T) {
	dir := setupTestRepo(t)
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	commit, _ := repo.CommitObject(head.Hash())
	tree, _ := commit.Tree()
	entry, err := tree.FindEntry("hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	res, err := nativeRevParse(context.Background(), dir, []string{"HEAD:hello.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(res.Stdout); got != entry.Hash.String() || got == head.Hash().String() {
		t.Fatalf("rev-parse HEAD:hello.txt = %q, want the blob %s (not HEAD %s)", got, entry.Hash, head.Hash())
	}
	res, err = nativeRevParse(context.Background(), dir, []string{"HEAD:missing"})
	if err != nil || res.ExitCode != 128 {
		t.Fatalf("missing path: res=%+v err=%v, want exit 128", res, err)
	}
}

func TestNativeSubmoduleServesOnlyUpdate(t *testing.T) {
	dir := setupTestRepo(t)
	for _, args := range [][]string{{"status"}, {"update", "--remote"}, {"foreach", "true"}, {}} {
		if _, err := nativeSubmodule(context.Background(), dir, args); !errors.Is(err, ErrUnsupported) {
			t.Errorf("submodule %q: err = %v, want ErrUnsupported", args, err)
		}
	}
	res, err := nativeSubmodule(context.Background(), dir, []string{"update", "--init", "--", "external/x"})
	if err != nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "did not match any submodule") {
		t.Fatalf("unknown path: res=%+v err=%v, want a pathspec error", res, err)
	}
}

// `submodule update --init --recursive` is the form a bootstrap script
// writes. It hydrates the submodules of each submodule too; without
// --recursive the nested one stays empty (todo b0f81504).
func TestNativeSubmoduleUpdateInitRecursive(t *testing.T) {
	needHostGit(t)
	base := t.TempDir()
	mk := func(name, file string) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, d, "init", "-q", "-b", "main")
		write(t, d, file, name+"\n")
		hostGit(t, d, "add", "-A")
		hostGit(t, d, "commit", "-q", "-m", "init")
		return d
	}
	addSub := func(parent, child, path string) {
		hostGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", child, path)
		hostGit(t, parent, "commit", "-q", "-m", "add "+path)
	}
	leaf := mk("leaf", "leaf.txt")
	mid := mk("mid", "mid.txt")
	addSub(mid, leaf, "inner")
	top := mk("top", "top.txt")
	addSub(top, mid, "outer")

	clone := func(name string) string {
		d := filepath.Join(base, name)
		hostGit(t, base, "clone", "-q", top, d)
		return d
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	flat := clone("flat")
	res, err := nativeSubmodule(context.Background(), flat, []string{"update", "--init"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("update --init: res=%+v err=%v", res, err)
	}
	if !exists(filepath.Join(flat, "outer", "mid.txt")) {
		t.Fatal("update --init did not check out the submodule")
	}
	if exists(filepath.Join(flat, "outer", "inner", "leaf.txt")) {
		t.Fatal("update --init without --recursive checked out the nested submodule")
	}

	deep := clone("deep")
	res, err = nativeSubmodule(context.Background(), deep, []string{"update", "--init", "--recursive"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("update --init --recursive: res=%+v err=%v", res, err)
	}
	for _, p := range []string{"outer/mid.txt", "outer/inner/leaf.txt"} {
		if !exists(filepath.Join(deep, filepath.FromSlash(p))) {
			t.Errorf("update --init --recursive: %s is missing", p)
		}
	}
	if !strings.Contains(res.Stdout, "Submodule path 'outer': checked out") {
		t.Errorf("stdout = %q, want the checked-out line for outer", res.Stdout)
	}
}
