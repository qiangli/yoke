package verify

import (
	"context"
	"errors"
	"fmt"
	"path"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// sourceCalls selects required calls from the root contract and the same
// changed paths in both trees. A nested contract owns its directory in the
// revision where it exists.
func sourceCalls(ctx context.Context, dir, baseSHA, candidateSHA string, gradedFromCandidate bool, graded, candidate Contract) ([]string, error) {
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		return nil, err
	}
	tree := func(sha string) (*object.Tree, error) {
		commit, err := repo.CommitObject(plumbing.NewHash(sha))
		if err != nil {
			return nil, err
		}
		return commit.Tree()
	}
	baseTree, err := tree(baseSHA)
	if err != nil {
		return nil, err
	}
	candidateTree, err := tree(candidateSHA)
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTreeWithOptions(ctx, baseTree, candidateTree, nil)
	if err != nil {
		return nil, fmt.Errorf("verify: compare source units: %w", err)
	}
	paths := map[string]bool{"contract.bsh": true}
	for _, change := range changes {
		paths[change.From.Name] = true
		paths[change.To.Name] = true
	}
	candidateCalls, err := sourceFunctionNames(candidateTree, paths, candidate.Functions)
	if err != nil {
		return nil, err
	}
	var baseCalls []string
	if !gradedFromCandidate {
		baseCalls, err = sourceFunctionNames(baseTree, paths, graded.Functions)
		if err != nil {
			return nil, err
		}
	}
	return union(baseCalls, candidateCalls), nil
}

func sourceFunctionNames(tree *object.Tree, paths map[string]bool, funcs []Function) ([]string, error) {
	var names []string
units:
	for _, f := range funcs {
		if f.Unit == "" || !paths[f.Unit] {
			continue
		}
		for dir := path.Dir(f.Unit); dir != "."; dir = path.Dir(dir) {
			entry, err := tree.FindEntry(path.Join(dir, "contract.bsh"))
			if err == nil && entry.Mode != filemode.Dir {
				continue units
			}
			if err != nil && !errors.Is(err, object.ErrEntryNotFound) {
				return nil, err
			}
		}
		names = append(names, f.Name)
	}
	return names, nil
}
