package git

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func resolveReadObject(repo *gogit.Repository, dir, spec string) (plumbing.Hash, error) {
	if rev, name, ok := SplitRevPath(spec); ok {
		rp, err := resolveReadPath(repo, dir, rev, name)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		return rp.Hash, nil
	}
	return resolveObjectName(repo, spec)
}

func resolveReadPath(repo *gogit.Repository, dir, rev, name string) (*RevPath, error) {
	if rev == "" {
		return nil, ErrUnsupported
	}
	if strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../") {
		wt, err := repo.Worktree()
		if err != nil {
			return nil, ErrUnsupported
		}
		name = filepath.ToSlash(relToRepoRoot(wt.Filesystem.Root(), dir, name))
		if name == "." {
			name = ""
		}
	}
	if strings.HasPrefix(name, "/") || name == "." || strings.Contains("/"+name+"/", "/../") ||
		strings.Contains("/"+name+"/", "/./") || strings.Contains(name, "//") {
		return nil, fmt.Errorf("invalid tree path %q", name)
	}
	h, err := resolveObjectName(repo, rev)
	if err != nil {
		return nil, err
	}
	rp, err := ResolveRevPath(repo, h.String(), name)
	if errors.Is(err, ErrPathNotInRev) || (rp != nil && strings.HasSuffix(name, "/") && rp.Mode != filemode.Dir) {
		return nil, fmt.Errorf("%w: path '%s' does not exist in '%s'", ErrPathNotInRev, name, rev)
	}
	if rp != nil {
		rp.Rev = rev
	}
	return rp, err
}

// Resolve object names without go-git's implicit conversion of tags to commits.
func resolveObjectName(repo *gogit.Repository, spec string) (plumbing.Hash, error) {
	base, suffix := spec, ""
	if i := strings.IndexAny(spec, "^~"); i >= 0 {
		base, suffix = spec[:i], spec[i:]
	}
	if base == "@" {
		base = "HEAD"
	}
	isHeadLog := strings.HasPrefix(base, "HEAD@{") && strings.HasSuffix(base, "}")
	if base == "" || !isHeadLog && strings.ContainsAny(base, "@{}") {
		return plumbing.ZeroHash, ErrUnsupported
	}
	var h plumbing.Hash
	switch {
	case isHeadLog:
		n, e := strconv.Atoi(base[6 : len(base)-1])
		if e != nil || n < 0 {
			return h, ErrUnsupported
		}
		wt, e := repo.Worktree()
		if e != nil {
			return h, e
		}
		res, e := showReflog(wt.Filesystem.Root(), []string{"--format=%H"}, false)
		if e != nil {
			return h, e
		}
		lines := strings.Fields(res.Stdout)
		if n >= len(lines) {
			return h, plumbing.ErrReferenceNotFound
		}
		h = plumbing.NewHash(lines[n])
	case len(base) == 40 && plumbing.IsHash(base):
		h = plumbing.NewHash(base)
	default:
		if len(base) >= 4 && len(base) < 40 && isLowerHex(strings.ToLower(base)) {
			iter, err := repo.Storer.IterEncodedObjects(plumbing.AnyObject)
			if err != nil {
				return h, err
			}
			defer iter.Close()
			err = iter.ForEach(func(o plumbing.EncodedObject) error {
				id := o.Hash()
				if strings.HasPrefix(id.String(), strings.ToLower(base)) && h != id {
					if !h.IsZero() {
						return fmt.Errorf("ambiguous object name %q", base)
					}
					h = id
				}
				return nil
			})
			if err != nil {
				return plumbing.ZeroHash, err
			}
		}
		if h.IsZero() {
			for _, rule := range plumbing.RefRevParseRules {
				ref, err := repo.Reference(plumbing.ReferenceName(fmt.Sprintf(rule, base)), true)
				if err == nil {
					h = ref.Hash()
					break
				}
			}
		}
		if h.IsZero() {
			return h, plumbing.ErrReferenceNotFound
		}
	}
	for suffix != "" {
		kind := suffix[0]
		suffix = suffix[1:]
		if kind == '^' && strings.HasPrefix(suffix, "{") {
			typ, rest, ok := strings.Cut(suffix[1:], "}")
			if !ok {
				return plumbing.ZeroHash, ErrUnsupported
			}
			suffix = rest
			switch typ {
			case "tree", "commit", "blob", "", "object":
				o, err := readPeeledObject(repo, h, typ != "object")
				if err != nil {
					return plumbing.ZeroHash, err
				}
				if c, ok := o.(*object.Commit); ok && typ == "tree" {
					h = c.TreeHash
					continue
				}
				if (typ == "tree" && o.Type() != plumbing.TreeObject) || (typ == "commit" && o.Type() != plumbing.CommitObject) || (typ == "blob" && o.Type() != plumbing.BlobObject) {
					return plumbing.ZeroHash, fmt.Errorf("%s is not a %s", spec, typ)
				}
				h = o.ID()
			default:
				return plumbing.ZeroHash, ErrUnsupported
			}
			continue
		}
		if kind != '^' && kind != '~' {
			return plumbing.ZeroHash, ErrUnsupported
		}
		n := 1
		i := 0
		for i < len(suffix) && suffix[i] >= '0' && suffix[i] <= '9' {
			i++
		}
		if i > 0 {
			var err error
			n, err = strconv.Atoi(suffix[:i])
			if err != nil {
				return plumbing.ZeroHash, ErrUnsupported
			}
		}
		suffix = suffix[i:]
		o, err := readPeeledObject(repo, h, true)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		c, ok := o.(*object.Commit)
		if !ok {
			return plumbing.ZeroHash, fmt.Errorf("%s is not a commit", spec)
		}
		h = c.Hash
		if kind == '^' && n > 0 {
			if n > c.NumParents() {
				return plumbing.ZeroHash, plumbing.ErrObjectNotFound
			}
			h = c.ParentHashes[n-1]
		}
		if kind == '~' {
			for range n {
				c, err = c.Parent(0)
				if err != nil {
					return plumbing.ZeroHash, err
				}
			}
			h = c.Hash
		}
	}
	return h, nil
}

func readPeeledObject(repo *gogit.Repository, h plumbing.Hash, peel bool) (object.Object, error) {
	for depth := 0; depth < 16; depth++ {
		o, err := repo.Object(plumbing.AnyObject, h)
		if err != nil {
			return nil, err
		}
		tag, ok := o.(*object.Tag)
		if !peel || !ok {
			return o, nil
		}
		h = tag.Target
	}
	return nil, ErrUnsupported
}

func resolveLogCommit(repo *gogit.Repository, spec string) (plumbing.Hash, error) {
	h, err := resolveObjectName(repo, spec+"^{commit}")
	if err != nil && strings.Contains(spec, "^{/") {
		// Preserve the engine's existing message search.
		if hash, err := repo.ResolveRevision(plumbing.Revision(spec)); err == nil {
			return *hash, nil
		}
	}
	return h, err
}
