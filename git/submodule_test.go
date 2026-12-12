package git

import (
	"context"
	"errors"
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
	for _, args := range [][]string{{"status"}, {"update", "--recursive"}, {}} {
		if _, err := nativeSubmodule(context.Background(), dir, args); !errors.Is(err, ErrUnsupported) {
			t.Errorf("submodule %q: err = %v, want ErrUnsupported", args, err)
		}
	}
	res, err := nativeSubmodule(context.Background(), dir, []string{"update", "--init", "--", "external/x"})
	if err != nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "did not match any submodule") {
		t.Fatalf("unknown path: res=%+v err=%v, want a pathspec error", res, err)
	}
}
