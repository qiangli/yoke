package src_test

import (
	"context"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

// Only a version line touches examples/; local has nothing of its own. The
// line is kept and the person is told.
func TestJudge3OnlyAVersionLineTouchesExamples(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	tip := judgeOwnCommit(t, dir, map[string]string{"examples/club/local.txt": "mine\n"})
	for _, args := range [][]string{{"update-ref", "refs/shaping/owner/line", tip}} {
		if res, err := ygit.Exec(context.Background(), dir, args); err != nil || res.ExitCode != 0 {
			t.Fatalf("%v %v", err, res)
		}
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "pristine"}); err != nil {
		t.Fatal(err)
	}
	if res, err := ygit.Exec(context.Background(), dir, []string{"update-ref", "refs/heads/local", plain}); err != nil || res.ExitCode != 0 {
		t.Fatalf("%v %v", err, res)
	}
	conflicts, err := src.Upgrade(home, "bashy", first)
	t.Logf("conflicts %v err %v", conflicts, err)
	if err == nil || !strings.Contains(err.Error(), "owner") {
		t.Errorf("the person was not told about the line")
	}
	if got, rerr := ygit.ResolveCommit(dir, "refs/shaping/owner/line"); rerr != nil || got != tip {
		t.Errorf("line = %s %v", got, rerr)
	}
	if _, entries, serr := ygit.Status(dir); serr != nil || len(entries) != 0 {
		t.Errorf("status = %v %v", entries, serr)
	}
	t.Logf("examples now %q, HEAD first=%v", readWork(t, dir, "examples/club/upstream.txt"), judgeHead(t, dir) == first)
}

// A changed file directly in examples/ is not a folder to save as a starter.
func TestJudge3ChangedFileAtTheTopOfExamples(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	dir := judgeAt(t, home, plain)
	judgeOwnCommit(t, dir, map[string]string{"examples/README.md": "mine\n"})
	_, err := src.Upgrade(home, "bashy", first)
	t.Logf("%v", err)
	if err == nil {
		t.Fatal("not refused")
	}
	if strings.Contains(err.Error(), "--source") && strings.Contains(err.Error(), "examples/README.md`") {
		t.Errorf("the fix saves a file as an app")
	}
}
