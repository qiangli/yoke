package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// preflightDivergentMerge preflights a divergent merge's incoming changes. The
// library merge can reconcile some overlapping edits, but CLI merge needs
// Git's strategy-specific rename, attribute and directory conflict rules.
func preflightDivergentMerge(repo *gogit.Repository, root string, ours, theirs plumbing.Hash) (plumbing.Hash, error) {
	base, err := mergeBaseHash(repo, ours, theirs)
	if err != nil {
		return base, err
	}
	left, err := collectChanges(repo, base, ours)
	if err != nil {
		return base, err
	}
	right, err := collectChanges(repo, base, theirs)
	if err != nil {
		return base, err
	}
	for _, changes := range []map[string]changeInfo{left, right} {
		var add, del bool
		for _, ch := range changes {
			add, del = add || !ch.deleted, del || ch.deleted
		}
		if add && del {
			return base, fmt.Errorf("%w: possible merge rename", ErrUnsupported)
		}
	}
	for name, ch := range right {
		if _, touched := left[name]; touched || ch.mode == filemode.Submodule {
			return base, fmt.Errorf("%w: overlapping or submodule merge path %s", ErrUnsupported, name)
		}
		for other := range left {
			if strings.HasPrefix(other, name+"/") || strings.HasPrefix(name, other+"/") {
				return base, fmt.Errorf("%w: file/directory merge conflict", ErrUnsupported)
			}
		}
	}
	paths, err := safePathsBetween(repo, root, base, theirs)
	if err != nil {
		return base, err
	}
	for _, p := range paths {
		if p.from == nil {
			if _, err := os.Lstat(filepath.Join(root, p.name)); !os.IsNotExist(err) {
				return base, fmt.Errorf("%w: merge path %s already exists", ErrUnsupported, p.name)
			}
		}
	}
	return base, nil
}

func mergeDiffStat(repo *gogit.Repository, before, after plumbing.Hash) (string, error) {
	base, err := resolveTree(repo, before)
	if err != nil {
		return "", err
	}
	target, err := resolveTree(repo, after)
	if err != nil {
		return "", err
	}
	stat, err := diffStatTrees(repo, base, target, nil, false, "")
	if err != nil {
		return "", err
	}
	changes, err := object.DiffTree(base, target)
	if err != nil {
		return "", err
	}
	return stat + commitModeSummary(changes), nil
}
