//go:build !windows

package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A worker can finish useful edits and then fail on its way out. Preservation
// is the default terminal behavior: the isolated branch gets an honest WIP
// commit, while the non-zero exit still leaves the run failed and unmergeable
// without the salvage gate.
//
// The WIP commit lands on the run branch, so it carries only the story scope:
// tracked edits and what the worker staged itself. Untracked files are never
// swept in (ClassGo sprint 743: a manager-only notes file the brief said never
// to commit ended up on the branch); they stay on disk, untracked and counted.
func TestWeaveStartPreservesDirtyFailedRunWithoutAutoCommitFlag(t *testing.T) {
	root := setupIsolationFixture(t)
	t.Chdir(root)
	if out, code := runWeave(t, "add", "preserve failed WIP", "--json"); code != 0 {
		t.Fatalf("weave add exit=%d: %s", code, out)
	}

	script := "printf 'partial work\\n' >> seed.txt; " +
		"printf 'staged\\n' > staged.txt; git add staged.txt; " +
		"printf 'manager only\\n' > MANAGER-NOTES.txt; " +
		"printf 'scratch\\n' > partial.txt; exit 7"
	out, code := runWeave(t, "start", "--issue", "1", "--pty", "never", "--json", "--", "sh", "-c", script)
	if code == 0 || !strings.Contains(out, "tool exited with 7") {
		t.Fatalf("failed worker result = exit %d, %s", code, out)
	}

	dir, _ := weaveQueueDir(root)
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	it := findWeaveItem(q, 1)
	if it == nil || it.State != "failed" || !it.AutoCommitted || it.CommitsAhead != 1 || it.Dirty || it.UntrackedFiles != 2 {
		t.Fatalf("terminal record did not preserve WIP without asserting success: %#v", it)
	}
	subject := gitT(t, it.Workspace, "log", "-1", "--format=%s")
	if !strings.Contains(subject, "work preserved from a run that exited 7") {
		t.Fatalf("preservation commit is not honest about failure: %q", subject)
	}
	names := gitT(t, it.Workspace, "show", "--name-only", "--format=", "HEAD")
	for _, want := range []string{"seed.txt", "staged.txt"} {
		if !strings.Contains(names, want) {
			t.Fatalf("preservation commit missing in-scope %s:\n%s", want, names)
		}
	}
	for _, p := range []string{"MANAGER-NOTES.txt", "partial.txt"} {
		if strings.Contains(names, p) {
			t.Fatalf("preservation commit swept untracked %s:\n%s", p, names)
		}
		if _, err := os.Stat(filepath.Join(it.Workspace, p)); err != nil {
			t.Fatalf("untracked %s must stay on disk: %v", p, err)
		}
	}
}
