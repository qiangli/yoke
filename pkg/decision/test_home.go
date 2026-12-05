package decision

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CheckTestWritePath rejects writes into the real account during isolated tests.
func CheckTestWritePath(path string) error {
	home := os.Getenv("BASHY_TEST_FORBIDDEN_HOME")
	if home == "" {
		return nil
	}
	within := func(root, target string) bool {
		rel, err := filepath.Rel(root, target)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	absHome, homeErr := filepath.Abs(home)
	absPath, pathErr := filepath.Abs(path)
	if homeErr != nil || pathErr != nil {
		return fmt.Errorf("test process cannot check write path %q against the real account: home: %v, path: %v. Isolate HOME and BASHY_HOME as internal/agentos TestMain does", path, homeErr, pathErr)
	}
	if within(absHome, absPath) || within(resolveWritePath(absHome), resolveWritePath(absPath)) {
		return fmt.Errorf("refusing write to %q: a test process would write into the real account. Isolate HOME and BASHY_HOME as internal/agentos TestMain does", path)
	}
	return nil
}

// A journal may not exist yet. Resolve symlinks in its existing parents too.
func resolveWritePath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if os.IsNotExist(err) && parent != path {
		if target, err := os.Readlink(path); err == nil {
			if !filepath.IsAbs(target) {
				target = filepath.Join(parent, target)
			}
			return resolveWritePath(target)
		}
		return filepath.Join(resolveWritePath(parent), filepath.Base(path))
	}
	return path
}
