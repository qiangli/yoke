package src_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

func judgeOwnCommit(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		writeWork(t, dir, name, body)
	}
	return commitWork(t, dir, "my change")
}

// Following the refusal's commands, both upgrades work and the person's
// change lives in their own starter.
func TestJudge2NextUpgradeAfterACarriedChange(t *testing.T) {
	home, plain, first, second := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	judgeOwnCommit(t, dir, map[string]string{"examples/club/local.txt": "mine\n"})
	_, refusalErr := src.Upgrade(home, "bashy", first)
	if refusalErr == nil {
		t.Fatal("first upgrade was not refused")
	}
	starter := followExamplesMoveFix(t, home, dir, refusalErr)
	if _, err := src.Upgrade(home, "bashy", first); err != nil {
		t.Fatalf("first: %v", err)
	}
	if _, err := src.Upgrade(home, "bashy", second); err != nil {
		t.Errorf("next upgrade: %v", err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "submodule two\n" {
		t.Errorf("upstream file = %q", got)
	}
	if got := readWork(t, starter, "local.txt"); got != "mine\n" {
		t.Errorf("change in own starter = %q", got)
	}
}

// The person and the new release changed the same line: that is a conflict,
// never a silent choice.
func TestJudge2BothChangedTheSameFile(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	tip := judgeOwnCommit(t, dir, map[string]string{"examples/club/upstream.txt": "mine\n"})
	conflicts, err := src.Upgrade(home, "bashy", first)
	t.Logf("conflicts %v err %v", conflicts, err)
	if err == nil && len(conflicts) == 0 {
		t.Errorf("the release's change to the same line was dropped without a word: %q", readWork(t, dir, "examples/club/upstream.txt"))
	}
	if err != nil && judgeHead(t, dir) != tip {
		t.Errorf("refused, yet moved")
	}
}

// A change that also touches another part of bashy.
func TestJudge2ChangeInsideAndOutside(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	tip := judgeOwnCommit(t, dir, map[string]string{"examples/club/local.txt": "mine\n", "main.go": "package main // mine\n"})
	conflicts, err := src.Upgrade(home, "bashy", first)
	t.Logf("conflicts %v err %v", conflicts, err)
	if err != nil {
		if judgeHead(t, dir) != tip {
			t.Errorf("refused, yet moved")
		}
		if !strings.Contains(err.Error(), "examples") || !strings.Contains(err.Error(), "Fix:") {
			t.Errorf("no way through named")
		}
	}
	if got := readWork(t, dir, "examples/club/local.txt"); got != "mine\n" {
		t.Errorf("my change = %q", got)
	}
}

func TestJudge2RunnableFileStaysRunnable(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	p := filepath.Join(dir, "examples/club/run.sh")
	writeWork(t, dir, "examples/club/run.sh", "#!/bin/sh\n")
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	judgeOwnCommit(t, dir, nil)
	_, refusalErr := src.Upgrade(home, "bashy", first)
	if refusalErr == nil {
		t.Fatal("upgrade was not refused")
	}
	starter := followExamplesMoveFix(t, home, dir, refusalErr)
	if _, err := src.Upgrade(home, "bashy", first); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(starter, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode()&0o100 == 0 {
		t.Errorf("mode in own starter = %v", st.Mode())
	}
}
