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

	// Forced salvage: the WIP commit is preserved in the private recovery
	// ref, and the untracked files it left out are never lost — retained on
	// disk by the guarded teardown or captured into that ref — and never
	// reach the run branch.
	workspace := it.Workspace
	if out, code := runWeave(t, "abandon", "1", "--yes", "--force", "--json"); code != 0 {
		t.Fatalf("--force abandon: exit=%d %s", code, out)
	}
	salvaged := gitT(t, root, "ls-tree", "-r", "--name-only", "refs/salvage/abandoned-1")
	for _, p := range []string{"seed.txt", "staged.txt"} {
		if !strings.Contains(salvaged, p) {
			t.Fatalf("forced salvage lost committed %s:\n%s", p, salvaged)
		}
	}
	for _, p := range []string{"MANAGER-NOTES.txt", "partial.txt"} {
		if _, err := os.Stat(filepath.Join(workspace, p)); err != nil && !strings.Contains(salvaged, p) {
			t.Fatalf("forced salvage lost untracked %s: not on disk (%v) and not in salvage ref:\n%s", p, err, salvaged)
		}
	}
	if heads := gitT(t, root, "for-each-ref", "--format=%(refname)", "refs/heads/agent/weave-issue-1"); heads != "" {
		if tree := gitT(t, root, "ls-tree", "-r", "--name-only", "agent/weave-issue-1"); strings.Contains(tree, "MANAGER-NOTES") {
			t.Fatalf("forced salvage leaked notes onto the run branch:\n%s", tree)
		}
	}
}

// A clean exit keeps the established auto-commit: a worker that finished
// with its deliverable as new, never-staged files — alone or next to tracked
// edits — gets all of it committed. Only failed runs are scope-restricted.
func TestWeaveStartCleanExitAutoCommitsUnstagedNewFiles(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         []string
	}{
		{"new-only", "printf 'new\\n' > feature.txt; mkdir -p pkg; printf 'pkg\\n' > pkg/new.go", []string{"feature.txt", "pkg/new.go"}},
		{"tracked-and-new", "printf 'edit\\n' >> seed.txt; printf 'new\\n' > feature.txt", []string{"seed.txt", "feature.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := setupIsolationFixture(t)
			t.Chdir(root)
			if out, code := runWeave(t, "add", "deliver", "--json"); code != 0 {
				t.Fatalf("weave add exit=%d: %s", code, out)
			}
			out, code := runWeave(t, "start", "--issue", "1", "--pty", "never", "--json", "--", "sh", "-c", tc.script)
			if code != 0 {
				t.Fatalf("clean worker exit=%d: %s", code, out)
			}
			dir, _ := weaveQueueDir(root)
			q, err := loadWeaveQueue(dir)
			if err != nil {
				t.Fatal(err)
			}
			it := findWeaveItem(q, 1)
			if it == nil || !it.AutoCommitted || it.CommitsAhead != 1 || it.Dirty || it.UntrackedFiles != 0 {
				t.Fatalf("clean exit did not auto-commit the deliverable: %#v", it)
			}
			if it.ExitCode == nil || *it.ExitCode != 0 {
				t.Fatalf("worker exit not recorded as clean: %#v", it.ExitCode)
			}
			subject := gitT(t, it.Workspace, "log", "-1", "--format=%s")
			if strings.Contains(subject, "work preserved from a run that exited") {
				t.Fatalf("clean exit used the failed-run message: %q", subject)
			}
			names := gitT(t, it.Workspace, "show", "--name-only", "--format=", "HEAD")
			for _, want := range tc.want {
				if !strings.Contains(names, want) {
					t.Fatalf("clean-exit auto-commit missing %s:\n%s", want, names)
				}
			}
		})
	}
}
