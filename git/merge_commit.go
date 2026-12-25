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
// nothing has changed. After the commit is made, call done.
func prepareMergeCommit(repo *gogit.Repository, root string, opts *gogit.CommitOptions, amend, partial bool) (done func(), err error) {
	done = func() {}
	idx, err := repo.Storer.Index()
	if err != nil {
		return done, fmt.Errorf("index: %w", err)
	}
	if !partial {
		for _, e := range idx.Entries {
			if e.Stage != 0 { // a merged entry is stage 0; go-git calls 1 "Merged"
				return done, fmt.Errorf("cannot commit: %s is unmerged; resolve it and run git add %s", e.Name, e.Name)
			}
		}
	}
	gitDir, err := resolveGitDir(root)
	if err != nil {
		return done, err
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "MERGE_HEAD"))
	if errors.Is(err, os.ErrNotExist) {
		return done, nil
	}
	if err != nil {
		return done, err
	}
	if amend {
		return done, errors.New("You are in the middle of a merge -- cannot amend.")
	}
	if partial {
		return done, errors.New("cannot do a partial commit during a merge.")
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
	return func() {
		for _, name := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "AUTO_MERGE"} {
			_ = os.Remove(filepath.Join(gitDir, name))
		}
	}, nil
}
