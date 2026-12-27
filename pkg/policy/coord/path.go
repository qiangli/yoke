package coord

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Canonical resolves a path before it becomes a queue, lock or ledger key.
// Other kinds have their own namespaces, even when their names look like paths.
func (r Ref) Canonical() Ref {
	if r.Kind == "path" && r.Name != "" {
		r.Name = resolvedPath(r.Name)
	}
	return r
}

// Walk in filesystem order. Abs and Clean would remove link/.. before we
// know which directory the link points into. Keep going past a missing name
// so a later .. can bring us back to an existing directory.
func resolvedPath(path string) string {
	if !filepath.IsAbs(path) {
		dir, err := os.Getwd()
		if err != nil {
			return filepath.Clean(path)
		}
		path = dir + string(filepath.Separator) + path
	}
	root := func(p string) (string, string) {
		vol := filepath.VolumeName(p)
		return vol + string(filepath.Separator), filepath.ToSlash(p[len(vol):])
	}
	done, rest := root(path)
	for links := 0; rest != ""; {
		var name string
		name, rest, _ = strings.Cut(rest, "/")
		switch name {
		case "", ".":
			continue
		case "..":
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, name)
		if target, err := os.Readlink(next); err == nil {
			links++
			if links > 64 {
				return filepath.Clean(path)
			}
			if filepath.IsAbs(target) {
				done, target = root(target)
			}
			rest = filepath.ToSlash(target) + "/" + rest
			continue
		}
		done = diskName(done, name, next)
	}
	return done
}

// Use the directory entry's spelling only where the filesystem accepts
// another case for this same object. Never fold a missing suffix.
func diskName(dir, name, path string) string {
	other := strings.ToLower(name)
	if other == name {
		other = strings.ToUpper(name)
	}
	if other == name {
		return path
	}
	alt, err := os.Lstat(filepath.Join(dir, other))
	if err != nil {
		return path
	}
	info, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, alt) {
		return path
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.EqualFold(entry.Name(), name) {
			if fi, err := entry.Info(); err == nil && os.SameFile(fi, info) {
				return filepath.Join(dir, entry.Name())
			}
		}
	}
	return path
}

// Project roots keep their original order and count in Roots. Members also
// includes aliases for cross-key matching and older ledger readers.
func projectPaths(roots []string) [][]string {
	groups := make([][]string, len(roots))
	for i, root := range roots {
		groups[i] = []string{root}
		if root != "" {
			if resolved := resolvedPath(root); resolved != root {
				groups[i] = append(groups[i], resolved)
			}
		}
	}
	return groups
}

func projectMembers(roots []string) []string {
	return slices.Concat(projectPaths(roots)...)
}

// PathName preserves the caller's spelling before any symlinks are followed.
type PathName struct {
	Typed    string `json:"typed"`
	Absolute string `json:"absolute"`
	Cleaned  string `json:"cleaned,omitempty"`
}

// Keep only the final ordinary component as spelled. Resolve the parent in
// filesystem order, including links before ..; a trailing slash, . or ..
// resolves the complete name instead.
func absolutePathName(path string) string {
	last := strings.LastIndex(path, string(filepath.Separator))
	if last < 0 {
		return resolvedPath(path)
	}
	base := path[last+1:]
	if base == "" || base == "." || base == ".." {
		return resolvedPath(path)
	}
	return filepath.Join(resolvedPath(path[:last+1]), base)
}

func (p party) display(ref Ref) Ref {
	if len(p.paths) > 0 {
		ref.Name = p.paths[0].Typed
	}
	return ref
}

// Prepare snapshots the caller's path before looking for an enclosing hold,
// joining a queue or trying a lock. Older readers already compare Members,
// so they also see the spelling that survives a symlink replacement.
func (r Request) Prepare() Request {
	if r.originalPath != "" {
		return r
	}
	r.Ref = mapBare(normRef(r.Ref))
	if r.Ref.Kind == "path" && r.Ref.Name != "" {
		r.originalPath = r.Ref.Name
		callerDir := r.Directory
		if !filepath.IsAbs(r.originalPath) {
			// Commands and script-wide turns use the process directory;
			// decorators supply their shell's current directory.
			if callerDir == "" {
				callerDir, _ = os.Getwd()
			}
			if callerDir != "" {
				r.Ref.Name = callerDir + string(filepath.Separator) + r.originalPath
			}
		}
		if filepath.IsAbs(r.Ref.Name) {
			// Preserve the caller's resolved folder and the cleaned text as typed.
			// Resolving the final link loses identity when that link moves.
			cleaned := filepath.Clean(r.Ref.Name)
			if !filepath.IsAbs(r.originalPath) && callerDir != "" {
				cleaned = filepath.Clean(filepath.Join(resolvedPath(callerDir), r.originalPath))
			}
			// Text cleaning is wrong for link/.. (it stays beside the link); the
			// resolved path is enough there.
			if slices.Contains(strings.Split(filepath.ToSlash(r.originalPath), "/"), "..") {
				cleaned = ""
			}
			r.pathNames = []PathName{{Typed: r.originalPath, Absolute: absolutePathName(r.Ref.Name), Cleaned: cleaned}}
		}
		// Resolve the uncleaned path so link/.. follows the link first.
		r.Ref = r.Ref.Canonical()
		if len(r.Members) == 0 {
			r.Members = []string{r.Ref.Name}
			if r.originalPath != r.Ref.Name {
				r.Members = append(r.Members, r.originalPath)
			}
		}
	}
	return r
}

// SameTarget is exact identity, without the containment used for conflicts.
// Both requests must have been prepared at their respective entry points.
func (r Request) SameTarget(other Request) bool {
	if r.Ref == other.Ref {
		return true
	}
	if r.originalPath == "" || other.originalPath == "" {
		return false
	}
	return matchPaths(r.pathParty(), other.pathParty(), false)
}

func (r Request) pathParty() party {
	return party{name: r.Ref.Name, members: r.Members, paths: r.pathNames}
}

// matchPaths compares snapshots only. Containment applies to resolved
// targets. A moved link retains its exact absolute name, not a subtree.
// Older records have only members, including the literal spelling.
func matchPaths(left, right party, containment bool) bool {
	if len(left.paths) > 0 && len(right.paths) > 0 {
		for _, x := range left.paths {
			for _, y := range right.paths {
				if x.Absolute == y.Absolute || (x.Cleaned != "" && x.Cleaned == y.Cleaned) {
					return true
				}
			}
		}
		x, y := left.name, right.name
		return x == y || (containment && (under(x, y) || under(y, x)))
	}
	a, b := left.members, right.members
	if len(a) == 0 && left.kind.Name == "path" {
		a = []string{left.name}
	}
	if len(b) == 0 && right.kind.Name == "path" {
		b = []string{right.name}
	}
	absoluteOnly := slices.ContainsFunc(a, filepath.IsAbs) && slices.ContainsFunc(b, filepath.IsAbs)
	for _, x := range a {
		if x == "" || (absoluteOnly && !filepath.IsAbs(x)) {
			continue
		}
		for _, y := range b {
			if y == "" || (absoluteOnly && !filepath.IsAbs(y)) {
				continue
			}
			if x == y || (containment && (under(x, y) || under(y, x))) {
				return true
			}
		}
	}
	return false
}

func (r Request) matchesPath(c *Claim) bool {
	if r.originalPath == "" || c.Address().Kind != "path" {
		return false
	}
	return matchPaths(r.pathParty(), claimParty(c), false)
}

// lookup runs under the ledger lock. A moved link can name several keys.
// Return all live holds of the caller, or one deterministic fallback.
func (r Request) lookup(b Backend) ([]*Claim, error) {
	fb, ok := b.(fileBackend)
	if !ok || r.originalPath == "" {
		c, err := b.Load(r.Ref.String())
		if err != nil || c == nil {
			return nil, err
		}
		return []*Claim{c}, nil
	}
	all, err := listFiles(fb.dir)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	var live []*Claim
	var ownExpired, other, elsewhere *Claim
	for _, c := range all {
		if c.Address().Kind != "path" {
			continue
		}
		own := sameHolder(c.Holder, r.Holder)
		stale := c.Stale(now)
		if stale && !own {
			continue
		}
		if !r.matchesPath(c) {
			// Keep the other-folder diagnostic separate from identity.
			if filepath.IsAbs(r.originalPath) || !slices.Contains(c.Members, r.originalPath) {
				continue
			}
			if elsewhere == nil || c.Resource < elsewhere.Resource {
				elsewhere = c
			}
			continue
		}
		switch {
		case own && !stale:
			live = append(live, c)
		case own:
			if ownExpired == nil || c.Resource < ownExpired.Resource {
				ownExpired = c
			}
		default:
			if other == nil || c.Resource < other.Resource {
				other = c
			}
		}
	}
	if len(live) > 0 {
		slices.SortFunc(live, func(a, b *Claim) int { return cmp.Compare(a.Resource, b.Resource) })
		return live, nil
	}
	if ownExpired != nil {
		return []*Claim{ownExpired}, nil
	}
	if other != nil {
		return []*Claim{other}, nil
	}
	if elsewhere != nil {
		return nil, fmt.Errorf("%w: path:%s matches another folder (%s)", ErrNotHeld, r.originalPath, elsewhere.Resource)
	}
	return nil, nil
}
