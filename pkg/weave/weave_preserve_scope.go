package weave

import (
	"fmt"
	"os/exec"
	"strings"
)

// weaveStagePreserveScope stages the content of the failed-run preservation
// commit (weavePreserveRunCommitAs).
//
// It stages tracked edits (`git add -u`) and keeps whatever the worker
// intentionally staged itself, including new files. It never adds an
// untracked file. Those used to be swept in by `git add -A` — in ClassGo sprint
// 743 that put a manager-only notes file, which the brief said never to commit,
// on the run branch and the manager had to rewrite it. Untracked files are now
// left on disk, still untracked, where they stay recoverable: the run's
// workspace survives the exit, the guarded teardown refuses to remove a
// workspace that holds them, and a forced teardown captures them into a
// salvage ref first.
//
// It reports whether the index differs from HEAD, i.e. whether a commit has
// anything to record.
func weaveStagePreserveScope(dir string) (bool, error) {
	if out, err := exec.Command(gitBin(), "-C", dir, "add", "-u").CombinedOutput(); err != nil {
		return false, fmt.Errorf("git add -u: %w: %s", err, strings.TrimSpace(string(out)))
	}
	q := exec.Command(gitBin(), "-C", dir, "diff", "--cached", "--quiet", "--ignore-submodules=none")
	err := q.Run()
	if err == nil {
		return false, nil
	}
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
		return true, nil
	}
	return false, fmt.Errorf("git diff --cached --quiet: %w", err)
}

// weavePreserveRunCommitAs is the failed-run preservation commit (non-zero
// exit, run error or kill): it lands on the run branch the conductor pulls,
// so it records only the story scope (weaveStagePreserveScope) and never
// sweeps untracked files. A clean exit keeps maybeAutoCommitAs, whose new
// files are the finished deliverable. Forced salvage
// (`abandon --force`, `prune --force`) keeps using maybeAutoCommitAs, whose
// full capture goes to refs/salvage/* recovery refs — never merged — right
// before the workspace is destroyed.
func weavePreserveRunCommitAs(workspace, msg, agent string) (bool, error) {
	weaveEnsureBashyExclude(workspace)
	staged, err := weaveStagePreserveScope(workspace)
	if err != nil || !staged {
		return false, err
	}
	return weaveCommitStagedAs(workspace, msg, agent)
}
