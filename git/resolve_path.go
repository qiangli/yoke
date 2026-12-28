package git

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolvePath follows filesystem components in order. In particular, a link
// before ".." is followed before the parent is selected. Only the final name
// may be absent when allowLastMissing is true.
func ResolvePath(base, path string, allowLastMissing bool) (string, error) {
	return resolvePath(base, path, true, allowLastMissing, false)
}

// ResolvePathEntry names the directory entry itself, even when it is a link.
// This is used for commands that replace or remove that entry.
func ResolvePathEntry(base, path string) (string, error) {
	return resolvePath(base, path, false, true, false)
}

// ResolveCreationPath resolves existing links and permits missing parent directories.
func ResolveCreationPath(base, path string, followLast bool) (string, error) {
	return resolvePath(base, path, followLast, true, true)
}

func resolvePath(base, path string, followLast, allowLastMissing, missingParents bool) (string, error) {
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(base) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		base = cwd + string(filepath.Separator) + base
	}
	if !filepath.IsAbs(path) {
		physical, err := resolveComponents(base, true, false, false)
		if err != nil {
			return "", err
		}
		path = physical + string(filepath.Separator) + path
	}
	return resolveComponents(path, followLast, allowLastMissing, missingParents)
}

func resolveComponents(path string, followLast, allowLastMissing, missingParents bool) (string, error) {
	volume := filepath.VolumeName(path)
	done := volume + string(filepath.Separator)
	parts := strings.FieldsFunc(path[len(volume):], func(r rune) bool { return r == '/' || r == '\\' && filepath.Separator == '\\' })
	links := 0
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		if part == "." {
			continue
		}
		if part == ".." {
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, part)
		if !followLast && len(parts) == 0 {
			return next, nil
		}
		info, err := os.Lstat(next)
		if os.IsNotExist(err) && missingParents {
			done = next
			continue
		}
		if os.IsNotExist(err) && allowLastMissing && len(parts) == 0 {
			return next, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 64 {
				return "", fmt.Errorf("too many links in %q", path)
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", err
			}
			if filepath.IsAbs(target) {
				volume = filepath.VolumeName(target)
				done = volume + string(filepath.Separator)
			}
			parts = append(strings.FieldsFunc(target[len(filepath.VolumeName(target)):], func(r rune) bool { return r == '/' || r == '\\' && filepath.Separator == '\\' }), parts...)
			continue
		}
		// On Windows, junctions can be reported as directories rather than
		// ModeSymlink. EvalSymlinks resolves their reparse point before '..'.
		if runtime.GOOS == "windows" && info.IsDir() {
			physical, err := filepath.EvalSymlinks(next)
			if err != nil {
				return "", err
			}
			if !strings.EqualFold(physical, next) {
				done = physical
				continue
			}
		}
		if len(parts) > 0 && !info.IsDir() {
			return "", fmt.Errorf("%s: not a directory", next)
		}
		done = next
	}
	return done, nil
}
