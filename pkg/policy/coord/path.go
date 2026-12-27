package coord

import (
	"os"
	"path/filepath"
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
