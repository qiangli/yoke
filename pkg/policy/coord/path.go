package coord

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	return r.originalPath == other.originalPath || r.originalPath == other.Ref.Name || r.Ref.Name == other.originalPath
}

func (r Request) matchesPath(c *Claim) bool {
	if r.originalPath == "" || c.Address().Kind != "path" {
		return false
	}
	for _, name := range c.Members {
		if name == r.originalPath || name == r.Ref.Name {
			return true
		}
	}
	return c.Resource == r.originalPath || c.Resource == r.Ref.Name
}

// A moved link may now resolve to a different ledger key. Prefer the
// original spelling and always commit against the record's actual key.
func (r Request) lookup(b Backend) (*Claim, error) {
	fb, ok := b.(fileBackend)
	if !ok || r.originalPath == "" {
		return b.Load(r.Ref.String())
	}
	all, err := listFiles(fb.dir)
	if err != nil {
		return nil, err
	}
	var match *Claim
	for _, c := range all {
		if !r.matchesPath(c) {
			continue
		}
		if c.Resource == r.originalPath || slices.Contains(c.Members, r.originalPath) {
			return c, nil
		}
		match = c
	}
	if match != nil {
		return match, nil
	}
	return b.Load(r.Ref.String())
}
