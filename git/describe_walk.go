package git

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// describeMode selects which names `describe` may use, as git-describe(1)
// has it: annotated tags by default, any tag with --tags, any ref with
// --all; --always falls back to the abbreviated commit id.
type describeMode struct {
	tags, all, always bool
}

// describeName is one name a commit can be described by. prio is git's:
// 2 annotated tag, 1 lightweight tag, 0 any other ref.
type describeName struct {
	path string // what is printed
	prio int
	when int64 // tagger time of an annotated tag
}

// errDescribeNone carries git's own message when nothing describes the commit.
type errDescribeNone struct{ msg string }

func (e *errDescribeNone) Error() string { return e.msg }

// describeNames reads the refs the way builtin/describe.c get_name does:
// refs/tags only, or every ref with --all; sorted by full ref name; one name
// per commit, the higher prio winning, the newer tagger date between two
// annotated tags, otherwise the first seen.
func describeNames(repo *gogit.Repository, all bool) (map[plumbing.Hash]*describeName, error) {
	iter, err := repo.References()
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var refs []plumbing.ReferenceName
	if err := iter.ForEach(func(ref *plumbing.Reference) error {
		n := ref.Name().String()
		if strings.HasPrefix(n, "refs/tags/") || (all && strings.HasPrefix(n, "refs/")) {
			refs = append(refs, ref.Name())
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i] < refs[j] })

	names := map[plumbing.Hash]*describeName{}
	for _, name := range refs {
		ref, err := repo.Reference(name, true)
		if err != nil {
			continue // a dangling symbolic ref
		}
		isTag := strings.HasPrefix(name.String(), "refs/tags/")
		peeled, annotated := ref.Hash(), false
		var when int64
		tagName := ""
		for range 16 { // chained tag objects
			tagObj, err := repo.TagObject(peeled)
			if err != nil {
				break
			}
			if !annotated {
				when, tagName = tagObj.Tagger.When.Unix(), tagObj.Name
			}
			annotated = true
			peeled = tagObj.Target
		}
		if _, err := repo.CommitObject(peeled); err != nil {
			continue // a tag on a tree or blob describes no commit
		}
		n := &describeName{when: when}
		switch {
		case annotated:
			n.prio = 2
		case isTag:
			n.prio = 1
		}
		switch {
		case annotated && all:
			n.path = "tags/" + tagName
		case annotated:
			n.path = tagName
		case all:
			n.path = strings.TrimPrefix(name.String(), "refs/")
		default:
			n.path = strings.TrimPrefix(name.String(), "refs/tags/")
		}
		old := names[peeled]
		if old == nil || old.prio < n.prio || (old.prio == 2 && n.prio == 2 && old.when < n.when) {
			names[peeled] = n
		}
	}
	return names, nil
}

// describeCommit names target the way `git describe` does (describe_commit in
// builtin/describe.c): the exact name when one points at it, else the nearest
// usable name as NAME-DEPTH-gABBREV, DEPTH being the commits target has that
// the named commit does not. It follows git's walk step for step: newest
// commit first, at most ten candidates, the smallest depth winning and the
// first found breaking a tie.
func describeCommit(repo *gogit.Repository, target plumbing.Hash, mode describeMode) (string, error) {
	names, err := describeNames(repo, mode.all)
	if err != nil {
		return "", err
	}
	if len(names) == 0 && !mode.always {
		return "", &errDescribeNone{"fatal: No names found, cannot describe anything.\n"}
	}
	usable := func(n *describeName) bool { return n != nil && (mode.tags || mode.all || n.prio == 2) }
	if n := names[target]; usable(n) {
		return n.path, nil
	}

	const seen, maxCandidates = uint32(1), 10
	type candidate struct {
		name   *describeName
		depth  int
		within uint32
		order  int
	}
	flags := map[plumbing.Hash]uint32{target: seen}
	commits := map[plumbing.Hash]*object.Commit{}
	load := func(h plumbing.Hash) *object.Commit {
		if c, ok := commits[h]; ok {
			return c
		}
		c, err := repo.CommitObject(h)
		if err != nil {
			c = nil // beyond a shallow boundary
		}
		commits[h] = c
		return c
	}
	first := load(target)
	if first == nil {
		return "", fmt.Errorf("describe: %s is not a commit", target)
	}
	// The queue is git's commit list: newest committer date first, a new
	// commit going after the ones of the same date.
	queue := []*object.Commit{first}
	insert := func(c *object.Commit) {
		i := 0
		for i < len(queue) && !queue[i].Committer.When.Before(c.Committer.When) {
			i++
		}
		queue = append(queue, nil)
		copy(queue[i+1:], queue[i:])
		queue[i] = c
	}
	pushParents := func(c *object.Commit) {
		for _, ph := range c.ParentHashes {
			p := load(ph)
			if p == nil {
				continue
			}
			if flags[ph]&seen == 0 {
				insert(p)
			}
			flags[ph] |= flags[c.Hash]
		}
	}

	var cands []*candidate
	var gaveUpOn *object.Commit
	unannotated, annotated, seenCommits := 0, 0, 0
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		seenCommits++
		if n := names[c.Hash]; n != nil {
			switch {
			case !usable(n):
				unannotated++
			case len(cands) < maxCandidates:
				t := &candidate{name: n, depth: seenCommits - 1, order: len(cands) + 1}
				t.within = 1 << uint(t.order)
				cands = append(cands, t)
				flags[c.Hash] |= t.within
				if n.prio == 2 {
					annotated++
				}
			default:
				gaveUpOn = c
			}
			if gaveUpOn != nil {
				break
			}
		}
		for _, t := range cands {
			if flags[c.Hash]&t.within == 0 {
				t.depth++
			}
		}
		if annotated > 0 && len(queue) == 0 {
			best, bestWithin := int(^uint(0)>>1), uint32(0)
			for _, t := range cands {
				if t.depth < best {
					best, bestWithin = t.depth, t.within
				} else if t.depth == best {
					bestWithin |= t.within
				}
			}
			if flags[c.Hash]&bestWithin == bestWithin {
				break
			}
		}
		pushParents(c)
	}

	if len(cands) == 0 {
		if mode.always {
			return describeAbbrev(repo, target)
		}
		if unannotated > 0 {
			return "", &errDescribeNone{fmt.Sprintf("fatal: No annotated tags can describe '%s'.\nHowever, there were unannotated tags: try --tags.\n", target)}
		}
		return "", &errDescribeNone{fmt.Sprintf("fatal: No tags can describe '%s'.\nTry --always, or create some tags.\n", target)}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].depth != cands[j].depth {
			return cands[i].depth < cands[j].depth
		}
		return cands[i].order < cands[j].order
	})
	best := cands[0]
	if gaveUpOn != nil {
		insert(gaveUpOn)
	}
	// finish_depth_computation: count what is left that the best name lacks.
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if flags[c.Hash]&best.within != 0 {
			rest := false
			for _, q := range queue {
				if flags[q.Hash]&best.within == 0 {
					rest = true
					break
				}
			}
			if !rest {
				break
			}
		} else {
			best.depth++
		}
		pushParents(c)
	}
	abbr, err := describeAbbrev(repo, target)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%d-g%s", best.name.path, best.depth, abbr), nil
}

func describeAbbrev(repo *gogit.Repository, h plumbing.Hash) (string, error) {
	a, err := newAbbreviator(repo)
	if err != nil {
		return "", ErrUnsupported
	}
	return a.abbrev(h, 0), nil
}

// describeGeneral is `git describe [--tags] [--all] [--always] [COMMIT]`.
func describeGeneral(dir, rev string, mode describeMode) (*ExecResult, error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	h, err := repo.ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return &ExecResult{Stderr: fmt.Sprintf("fatal: Not a valid object name %s\n", rev), ExitCode: 128}, nil
	}
	name, err := describeCommit(repo, *h, mode)
	var none *errDescribeNone
	switch {
	case errors.As(err, &none):
		return &ExecResult{Stderr: none.msg, ExitCode: 128}, nil
	case err != nil:
		return nil, err
	}
	return &ExecResult{Stdout: name + "\n"}, nil
}

// submoduleRevName is compute_rev_name in builtin/submodule--helper.c: the
// first of `describe`, `describe --tags`, `describe --contains` and
// `describe --all --always` that names the commit. `--contains` names a
// commit from a tag that descends from it; that naming is not served here,
// so when it would apply the caller gets ErrUnsupported and no guess.
func submoduleRevName(repo *gogit.Repository, h plumbing.Hash) (string, error) {
	for _, mode := range []describeMode{{}, {tags: true}} {
		name, err := describeCommit(repo, h, mode)
		var none *errDescribeNone
		if err == nil {
			return name, nil
		}
		if !errors.As(err, &none) {
			return "", err
		}
	}
	contained, err := tagContains(repo, h)
	if err != nil {
		return "", err
	}
	if contained {
		return "", ErrUnsupported
	}
	return describeCommit(repo, h, describeMode{all: true, always: true})
}

// tagContains reports whether any tag descends from h.
func tagContains(repo *gogit.Repository, h plumbing.Hash) (bool, error) {
	names, err := describeNames(repo, false)
	if err != nil {
		return false, err
	}
	seen := map[plumbing.Hash]bool{}
	var stack []plumbing.Hash
	for tip := range names {
		stack = append(stack, tip)
	}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == h {
			return true, nil
		}
		if seen[cur] {
			continue
		}
		seen[cur] = true
		c, err := repo.CommitObject(cur)
		if err != nil {
			continue
		}
		stack = append(stack, c.ParentHashes...)
	}
	return false, nil
}
