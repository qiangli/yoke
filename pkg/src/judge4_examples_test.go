package src_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

// A person changed examples/today; the release has it as bundled/today.
// Before the printed steps take the change out of local, one of them must
// have saved it.
func TestJudge4BundledChangeIsSavedFirst(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	seed := filepath.Join(home, "seed", "bashy")
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: seed, Branch: first}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, seed, "bundled/club/local.txt", "starter copy\n")
	next := commitWork(t, seed, "club moved to bundled")
	dir := judgeAt(t, home, plain)
	judgeOwnCommit(t, dir, map[string]string{"examples/club/local.txt": "mine\n"})
	_, err := src.Upgrade(home, "bashy", next)
	if err == nil {
		t.Fatal("not refused")
	}
	save := strings.Index(err.Error(), "bashy app add ")
	drop := strings.Index(err.Error(), "git -C ")
	if save < 0 || drop < save {
		t.Errorf("the steps drop the change without saving it:\n%v", err)
	}
	starter := followExamplesMoveFix(t, home, dir, err)
	if _, err := src.Upgrade(home, "bashy", next); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(starter, "local.txt")); string(raw) != "mine\n" {
		t.Errorf("my change = %q", raw)
	}
	if got := readWork(t, dir, "bundled/club/local.txt"); got != "starter copy\n" {
		t.Errorf("bundled = %q", got)
	}
}
