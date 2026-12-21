package git

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// nativeDescribe implements `git describe --tags --exact-match [commit-ish]`
// (and `git describe --exact-match` without --tags). It prints the tag
// pointing exactly at the commit (annotated wins over lightweight; newest
// annotated wins; otherwise lexicographically smallest) and exits 0. When
// no matching tag exists it exits 128 with git's message:
//   - "fatal: No names found, cannot describe anything." when the repo has
//     no tags at all
//   - "fatal: Not a valid object name <rev>" when the commit-ish cannot be
//     resolved (and the repo has at least one tag)
//   - "fatal: no tag exactly matches '<full-sha>'" when tags exist but none
//     points at the commit (respecting --tags filtering)
//
// Without --exact-match it serves `git describe [--tags] [--all] [--always]
// [commit-ish]` through describeGeneral. Any other flag (--long, --abbrev,
// --contains, --dirty, --match ...) returns ErrUnsupported so callers fall
// back.
func nativeDescribe(_ context.Context, dir string, args []string) (*ExecResult, error) {
	tagsFlag := false
	exactMatch := false
	allFlag, alwaysFlag := false, false
	var positionals []string
	for _, a := range args {
		switch {
		case a == "--tags":
			tagsFlag = true
		case a == "--all":
			allFlag = true
		case a == "--always":
			alwaysFlag = true
		case a == "--exact-match":
			exactMatch = true
		case a == "--exact-match=1" || a == "--exact-match=true":
			exactMatch = true
		case strings.HasPrefix(a, "-"):
			// Any other flag (including --long, --abbrev etc.)
			// is unsupported — fail loudly per repo contract.
			return nil, ErrUnsupported
		default:
			positionals = append(positionals, a)
		}
	}
	if len(positionals) > 1 {
		return nil, ErrUnsupported
	}
	rev := "HEAD"
	if len(positionals) == 1 {
		rev = positionals[0]
	}
	if !exactMatch {
		return describeGeneral(dir, rev, describeMode{tags: tagsFlag, all: allFlag, always: alwaysFlag})
	}
	if allFlag || alwaysFlag {
		return nil, ErrUnsupported
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}

	// Collect all tags (total count decides the "No names found" message).
	type tagInfo struct {
		name        string
		hash        plumbing.Hash // ref hash (tag object hash for annotated, commit for lightweight)
		isAnnotated bool
		when        time.Time
		peeled      plumbing.Hash // peeled commit hash
	}
	var all []tagInfo
	iter, err := repo.Tags()
	if err != nil {
		return nil, ErrUnsupported
	}
	defer iter.Close()
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		name := ref.Name().Short()
		hash := ref.Hash()
		all = append(all, tagInfo{name: name, hash: hash})
		return nil
	}); err != nil {
		return nil, ErrUnsupported
	}
	if len(all) == 0 {
		return &ExecResult{
			Stderr:   "fatal: No names found, cannot describe anything.\n",
			ExitCode: 128,
		}, nil
	}

	// Resolve the commit-ish. Git's message when it cannot be resolved
	// (and at least one tag exists) is "fatal: Not a valid object name <rev>".
	hashPtr, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		// Distinguish: if rev is empty/unresolvable, git reports Not a valid object name.
		// We have at least one tag, so this is the correct branch.
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: Not a valid object name %s\n", rev),
			ExitCode: 128,
		}, nil
	}
	targetHash := *hashPtr
	fullSHA := targetHash.String()

	// Peel each tag to its commit and decide annotated vs lightweight.
	// Annotated = ref points to a tag object. Lightweight = directly to commit.
	var candidates []tagInfo
	for _, ti := range all {
		peeled := ti.hash
		isAnnotated := false
		var when time.Time
		// Peel tag objects (usually one level; loop to handle chained tags).
		seen := map[plumbing.Hash]bool{}
		for {
			if seen[peeled] {
				break
			}
			seen[peeled] = true
			tagObj, err := repo.TagObject(peeled)
			if err != nil {
				break
			}
			isAnnotated = true
			if when.IsZero() {
				when = tagObj.Tagger.When
			}
			peeled = tagObj.Target
		}
		ti.isAnnotated = isAnnotated
		ti.when = when
		ti.peeled = peeled
		if peeled == targetHash {
			// Respect --tags filtering: without --tags only annotated are candidates.
			if !tagsFlag && ti.isAnnotated == false {
				continue
			}
			candidates = append(candidates, ti)
		}
	}

	if len(candidates) == 0 {
		return &ExecResult{
			Stderr:   fmt.Sprintf("fatal: no tag exactly matches '%s'\n", fullSHA),
			ExitCode: 128,
		}, nil
	}

	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.isAnnotated != b.isAnnotated {
			return a.isAnnotated // annotated first
		}
		if a.isAnnotated && b.isAnnotated {
			if !a.when.Equal(b.when) {
				return a.when.After(b.when) // newest first
			}
			return a.name < b.name
		}
		// both lightweight
		return a.name < b.name
	})

	chosen := candidates[0]
	return &ExecResult{Stdout: chosen.name + "\n"}, nil
}
