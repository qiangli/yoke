package git

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/gcfg"
	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/config"
	raw "github.com/go-git/go-git/v5/plumbing/format/config"
)

// Expand each include at the directive so repeated keys retain file order.
func globalConfigForRepo(dir string) (*config.Config, error) {
	paths, err := config.ReadPaths(config.GlobalScope)
	if err != nil {
		return nil, err
	}
	return configFromPaths(dir, paths)
}

func configFromPaths(dir string, paths []string) (*config.Config, error) {
	adminDir := func() string {
		if root, _, e := mainGitDir(dir); e == nil {
			if admin, e := resolveGitDir(root); e == nil {
				return admin
			}
		}
		if repo, e := openLinkedStorage(dir, true); e == nil {
			if st, ok := repo.Storer.(interface{ Filesystem() billy.Filesystem }); ok {
				return st.Filesystem().Root()
			}
		}
		return ""
	}
	merged := raw.New()
	var read func(string, int) error
	read = func(file string, depth int) error {
		f, err := os.Open(file)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		defer f.Close()
		if depth > 10 {
			return fmt.Errorf("config include depth exceeded at %s", file)
		}
		return gcfg.ReadWithCallback(f, func(section, sub, key, value string, implicit bool) error {
			if key == "" {
				return nil
			}
			merged.AddOption(section, sub, key, value)
			if !strings.EqualFold(key, "path") || !(strings.EqualFold(section, "include") || strings.EqualFold(section, "includeIf")) {
				return nil
			}
			path := includePath(file, value)
			if strings.EqualFold(section, "includeIf") {
				ok, err := includeCondition(sub, file, adminDir())
				if err != nil {
					if _, e := os.Stat(path); os.IsNotExist(e) {
						return nil
					}
					return err
				}
				if !ok {
					return nil
				}
			}
			return read(path, depth+1)
		})
	}
	for _, path := range paths {
		if err := read(path, 0); err != nil {
			return nil, err
		}
	}
	var data bytes.Buffer
	if err := raw.NewEncoder(&data).Encode(merged); err != nil {
		return nil, err
	}
	return config.ReadConfig(&data)
}

func includePath(file, value string) string {
	if strings.HasPrefix(value, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, value[2:])
	}
	if filepath.IsAbs(value) {
		return value
	}
	return filepath.Join(filepath.Dir(file), value)
}

func includeCondition(condition, file, admin string) (bool, error) {
	kind, pattern, _ := strings.Cut(condition, ":")
	var target string
	trailing := strings.HasSuffix(pattern, "/")
	switch strings.ToLower(kind) {
	case "hasconfig":
		return false, fmt.Errorf("native git cannot evaluate includeIf %s", condition)
	case "onbranch":
		if admin == "" {
			return false, nil
		}
		head, e := os.ReadFile(filepath.Join(admin, "HEAD"))
		if e != nil {
			return false, nil
		}
		var ok bool
		target, ok = strings.CutPrefix(strings.TrimSpace(string(head)), "ref: refs/heads/")
		if !ok {
			return false, nil
		}
	case "gitdir", "gitdir/i":
		if admin == "" {
			return false, nil
		}
		target = filepath.ToSlash(admin)
		switch {
		case strings.HasPrefix(pattern, "./"), strings.HasPrefix(pattern, "~/"):
			pattern = filepath.ToSlash(includePath(file, pattern))
		case !filepath.IsAbs(pattern):
			pattern = "**/" + pattern
		}
	default:
		return false, nil
	}
	if trailing {
		pattern = strings.TrimSuffix(pattern, "/") + "/**"
	}
	match := func(path string) bool {
		return ignoreGlob(strings.Split(pattern, "/"), strings.Split(path, "/"), strings.EqualFold(kind, "gitdir/i"))
	}
	if match(target) {
		return true, nil
	}
	if strings.HasPrefix(strings.ToLower(kind), "gitdir") {
		if real, e := filepath.EvalSymlinks(admin); e == nil {
			if match(filepath.ToSlash(real)) {
				return true, nil
			}
			// Canonicalize the literal prefix without resolving wildcards.
			prefix := pattern
			if i := strings.IndexAny(prefix, "*?["); i >= 0 {
				prefix = prefix[:i]
			}
			if i := strings.LastIndexByte(prefix, '/'); i > 0 {
				if physical, e := filepath.EvalSymlinks(prefix[:i]); e == nil {
					pattern = filepath.ToSlash(physical) + pattern[i:]
					return match(filepath.ToSlash(real)), nil
				}
			}
		}
	}
	return false, nil
}
