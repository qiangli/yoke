package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// prepareMergeCommit makes a commit that concludes a merge record every side.
// Git keeps the merged commits in MERGE_HEAD until that commit is made; go-git
// does not know the file, so the commit had HEAD as its only parent and the
// merged side was lost from the history.
//
// partial is a commit of some paths only. An error has git's own text and
// nothing has changed. After the commit is made, call done: as in git, it also
// drops the message a squash merge left.
func prepareMergeCommit(repo *gogit.Repository, root string, opts *gogit.CommitOptions, amend, partial bool) (done func(), err error) {
	done = func() {}
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return done, err
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "MERGE_HEAD"))
	merging := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return done, err
	}
	if merging && partial {
		return done, errors.New("cannot do a partial commit during a merge.")
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return done, fmt.Errorf("index: %w", err)
	}
	for _, e := range idx.Entries {
		if e.Stage != 0 { // a merged entry is stage 0; go-git calls 1 "Merged"
			return done, fmt.Errorf("cannot commit: %s is unmerged; resolve it and run git add %s", e.Name, e.Name)
		}
	}
	done = func() { removeState(gitDir, "MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "AUTO_MERGE", "SQUASH_MSG") }
	if !merging {
		return done, nil
	}
	if amend {
		return done, errors.New("You are in the middle of a merge -- cannot amend.")
	}
	head, err := repo.Head()
	if err != nil {
		return done, fmt.Errorf("HEAD: %w", err)
	}
	parents := []plumbing.Hash{head.Hash()}
	for _, line := range strings.Fields(string(data)) {
		h := plumbing.NewHash(line)
		if _, err := repo.CommitObject(h); err != nil {
			return done, fmt.Errorf("MERGE_HEAD names %s, which is not a commit here", line)
		}
		parents = append(parents, h)
	}
	// A merge may have the tree of its first parent.
	opts.Parents, opts.AllowEmptyCommits = parents, true
	return done, nil
}

func removeState(gitDir string, names ...string) {
	for _, name := range names {
		_ = os.Remove(filepath.Join(gitDir, name))
	}
}

// mergeInProgress reports a merge that waits for its commit.
func mergeInProgress(root string) bool {
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return false
	}
	_, err = os.Lstat(filepath.Join(gitDir, "MERGE_HEAD"))
	return err == nil
}

// endOperation forgets a merge, cherry-pick or revert in progress, as git does
// when a reset or a forced checkout gives it up. Kept, MERGE_HEAD would make
// the next commit claim to contain the merged side.
func endOperation(root string) {
	if gitDir, err := resolveGitDir(root); err == nil {
		removeState(gitDir, "MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "AUTO_MERGE", "MERGE_RR", "SQUASH_MSG", "CHERRY_PICK_HEAD", "REVERT_HEAD")
	}
}

// keepIndex returns a function that puts the index file back as it is now, for
// a command that stages first and is refused later.
func keepIndex(repo *gogit.Repository, wt *gogit.Worktree) (restore func()) {
	path := repoIndexPath(repo, wt)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return func() { _ = os.Remove(path) }
	}
	if err != nil {
		return func() {}
	}
	return func() { _ = os.WriteFile(path, data, 0o644) }
}
