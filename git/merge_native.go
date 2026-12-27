package git

import (
	"fmt"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// preflightDivergentMerge preflights a divergent merge's incoming changes. The
// library merge can reconcile some overlapping edits, but CLI merge needs
// Git's strategy-specific rename, attribute and directory conflict rules.
func preflightDivergentMerge(repo *gogit.Repository, ours, theirs plumbing.Hash) (plumbing.Hash, error) {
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
		if ch.mode == filemode.Submodule {
			return base, fmt.Errorf("%w: submodule merge path %s", ErrUnsupported, name)
		}
		if other, touched := left[name]; touched {
			// A delete/modify or content conflict can be reported by the
			// engine after it checks the index and local edits.
			switch {
			case other.deleted != ch.deleted:
			case !ch.deleted && other.mode == ch.mode && other.hash != ch.hash:
				_, clean, err := tryDiff3(repo, base, name, other, ch)
				if err != nil {
					return base, err
				}
				if !clean {
					break
				}
				fallthrough
			default:
				return base, fmt.Errorf("%w: overlapping merge path %s", ErrUnsupported, name)
			}
		}
		for other := range left {
			if strings.HasPrefix(other, name+"/") || strings.HasPrefix(name, other+"/") {
				return base, fmt.Errorf("%w: file/directory merge conflict", ErrUnsupported)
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
