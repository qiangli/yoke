package src_test

import (
	"os"
	"path/filepath"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

func judgeAt(t *testing.T, home, commit string) string {
	t.Helper()
	t.Setenv("BASHY_SRC_COMMIT", commit)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func judgeHead(t *testing.T, dir string) string {
	t.Helper()
	h, err := ygit.ResolveCommit(dir, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// An uncommitted edit inside the submodule survives a moved pin, and a
// refusal leaves the checkout at its old release.
func TestJudgeUncommittedEditWhenThePinMoves(t *testing.T) {
	home, _, first, second := examplesFixture(t)
	dir := judgeAt(t, home, first)
	writeWork(t, dir, "examples/club/local.txt", "mine\n")
	before := judgeHead(t, dir)
	_, err := src.Upgrade(home, "bashy", second)
	t.Logf("upgrade error: %v", err)
	if got := readWork(t, dir, "examples/club/local.txt"); got != "mine\n" {
		t.Errorf("edit lost: %q", got)
	}
	if err != nil && judgeHead(t, dir) != before {
		t.Errorf("refused, yet the checkout moved")
	}
	if err == nil {
		if got := readWork(t, dir, "examples/club/upstream.txt"); got != "submodule two\n" {
			t.Errorf("reported success with old examples: %q", got)
		}
	}
}

// A local commit to the old plain folder is kept across the move, or the
// upgrade is refused with everything as it was.
func TestJudgeCommittedEditAcrossTheMove(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/club/local.txt", "mine\n")
	tip := commitWork(t, dir, "my change")
	conflicts, err := src.Upgrade(home, "bashy", first)
	t.Logf("conflicts %v error: %v", conflicts, err)
	if got := readWork(t, dir, "examples/club/local.txt"); got != "mine\n" {
		t.Errorf("local change = %q", got)
	}
	if err != nil {
		if judgeHead(t, dir) != tip {
			t.Errorf("refused, yet local moved")
		}
		if got := readWork(t, dir, "examples/club/upstream.txt"); got != "plain\n" {
			t.Errorf("refused, yet examples = %q", got)
		}
	}
	if _, entries, serr := ygit.Status(dir); serr != nil || len(entries) != 0 {
		t.Errorf("status = %v %v", entries, serr)
	}
}

// Offline without the examples: the upgrade changes nothing.
func TestJudgeOfflineUpgradeChangesNothing(t *testing.T) {
	home, plain, _, second := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	seed := filepath.Join(home, "seed", "bashy")
	res, err := ygit.ResolveCommit(seed, second)
	if err != nil {
		t.Fatal(err)
	}
	_ = res
	writeWork(t, seed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = https://example.invalid/examples.git\n")
	remote := pinStack(t, seed, "remote", map[string]string{"examples": "1111111111111111111111111111111111111111"})
	_, err = src.Upgrade(home, "bashy", remote)
	t.Logf("error: %v", err)
	if err == nil {
		t.Fatal("no error")
	}
	if judgeHead(t, dir) != plain {
		t.Errorf("checkout moved although the examples could not be had")
	}
	if raw, rerr := os.ReadFile(filepath.Join(dir, "examples/club/upstream.txt")); rerr != nil || string(raw) != "plain\n" {
		t.Errorf("examples gone: %q %v", raw, rerr)
	}
}

// Going back to a release with the plain folder works.
func TestJudgeBackToThePlainFolder(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, first)
	_, err := src.Upgrade(home, "bashy", plain)
	t.Logf("error: %v", err)
	want := "plain\n"
	if err != nil {
		want = "submodule one\n"
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != want {
		t.Errorf("examples = %q want %q", got, want)
	}
	if _, entries, serr := ygit.Status(dir); serr != nil || len(entries) != 0 {
		t.Errorf("status = %v %v", entries, serr)
	}
}
