package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	raw "github.com/go-git/go-git/v5/plumbing/format/config"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/qiangli/yoke/pkg/atlas"
)

// gitConfinedEnv names the workspace root a gateway call already vetted. The
// gateway sets it for a lowered git read; without it nothing here changes.
const gitConfinedEnv = "BASHY_GIT_CONFINED"

// confineReadGuard refuses a reading command whose repository reaches
// elsewhere through a pointer: a ".git" gitfile, a commondir of a linked
// admin dir, an objects/info/alternates entry, or the repository's own
// config include.path. The repository itself is hostile data — every
// pointer it carries was written by whoever made it — so a pointer is
// believed only when its target also resolves inside the confined root.
// Everything the pointer would surface (refs, objects, a committed file's
// name or content) stays unread. No read runs hooks, diff drivers,
// fsmonitors or aliases, and worktree symlinks are shown as links, so these
// pointers are the ways a read can step outside.
//
// A nil result means the call is unconfined or everything stays inside.
func confineReadGuard(dir, verb string) *ExecResult {
	if !atlas.GitReadSubcommand(verb) {
		return nil
	}
	root := strings.TrimSpace(os.Getenv(gitConfinedEnv))
	if root == "" {
		packfile.LoadLimit.Store(0)
		return nil
	}
	// A size asked of a pack now also answers for the bases an object is
	// built on, so the size guard holds for a delta on a huge base.
	packfile.LoadLimit.Store(confinedReadLimit)
	confine, err := filepath.EvalSymlinks(root)
	if err != nil {
		return confinedReadRefusal(verb, "the workspace", root)
	}
	work, marker, err := worktreeRoot(dir)
	if err != nil {
		return nil // no repository here; the command fails on its own below
	}
	if !insideConfine(confine, work) {
		return confinedReadRefusal(verb, "the work tree", confine)
	}
	admin := marker
	info, err := os.Lstat(marker)
	if err != nil {
		return nil
	}
	if info.Mode()&os.ModeSymlink != 0 {
		link, err := os.Readlink(marker)
		if err != nil {
			return nil
		}
		target := relativeTo(work, link)
		if !insideConfine(confine, target) {
			return confinedReadRefusal(verb, "the .git link", confine)
		}
		if st, err := os.Stat(target); err != nil {
			return confinedReadRefusal(verb, "the repository", confine)
		} else if !st.IsDir() {
			raw, err := os.ReadFile(target)
			if err != nil {
				return nil
			}
			line := strings.TrimSpace(string(raw))
			inner, ok := strings.CutPrefix(line, "gitdir: ")
			if !ok {
				admin = target
			} else {
				admin = relativeTo(work, strings.TrimSpace(inner))
				if !insideConfine(confine, admin) {
					return confinedReadRefusal(verb, "the .git file", confine)
				}
			}
		} else {
			admin = target
		}
	} else if !info.IsDir() {
		raw, err := os.ReadFile(marker)
		if err != nil {
			return nil
		}
		line := strings.TrimSpace(string(raw))
		target, ok := strings.CutPrefix(line, "gitdir: ")
		if !ok {
			return nil
		}
		admin = relativeTo(work, strings.TrimSpace(target))
		if !insideConfine(confine, admin) {
			return confinedReadRefusal(verb, "the .git file", confine)
		}
	}
	admin, err = filepath.EvalSymlinks(admin)
	if err != nil {
		return confinedReadRefusal(verb, "the repository", confine)
	}
	if common := readPointerFile(filepath.Join(admin, "commondir"), admin); common != "" {
		if !insideConfine(confine, common) {
			return confinedReadRefusal(verb, "the admin directory", confine)
		}
		admin = common
	}
	objects := filepath.Join(admin, "objects")
	for _, line := range readAlternatesFile(filepath.Join(objects, "info", "alternates")) {
		target := alternateTarget(line, objects, admin)
		if target == "" {
			continue // absent: the engine skips it, and so reads nothing
		}
		if !insideConfine(confine, target) {
			return confinedReadRefusal(verb, "an objects/info/alternates entry", confine)
		}
	}
	if outsideInclude(admin, confine) {
		return confinedReadRefusal(verb, "a config include", confine)
	}
	return nil
}

// outsideInclude reports whether the repository's own config has an include
// target that exists outside the confined root. The engine follows these
// (config_include.go) when a read looks up a config key, so an include is a
// read of that file, parsed as config. An absent target is skipped, as the
// engine skips it.
func outsideInclude(admin, confine string) bool {
	file := filepath.Join(admin, "config")
	f, err := os.Open(file)
	if err != nil {
		return false
	}
	defer f.Close()
	outside := false
	err = raw.ReadWithCallback(f, func(section, sub, key, value string, implicit bool) error {
		if outside || !strings.EqualFold(key, "path") {
			return nil
		}
		if !(strings.EqualFold(section, "include") || strings.EqualFold(section, "includeIf")) {
			return nil
		}
		target := includePath(file, value)
		if _, err := os.Stat(target); err != nil {
			return nil
		}
		if !insideConfine(confine, target) {
			outside = true
		}
		return nil
	})
	if err != nil {
		return false // a malformed config fails on its own when the command opens it
	}
	return outside
}

// worktreeRoot finds the nearest folder above dir that holds a .git marker,
// as git searches, and returns it with the marker path.
func worktreeRoot(dir string) (string, string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for {
		marker := filepath.Join(abs, ".git")
		if _, err := os.Lstat(marker); err == nil {
			return abs, marker, nil
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return "", "", fmt.Errorf("%s has no worktree", dir)
		}
		abs = parent
	}
}

// readPointerFile reads a one-line relative pointer (commondir) and returns
// its resolved target, or "" when the file is absent or unreadable.
func readPointerFile(path, base string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	if line == "" {
		return ""
	}
	return relativeTo(base, line)
}

// readAlternatesFile returns the meaningful lines of an alternates file,
// nil when the file is absent.
func readAlternatesFile(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lines = append(lines, line)
	}
	return lines
}

// alternateTarget resolves one alternates line the way the engine may:
// against the objects directory, then the admin directory. A target that
// exists under neither reading returns "", since nothing is read from it.
func alternateTarget(line, objects, admin string) string {
	for _, base := range []string{objects, admin} {
		target := relativeTo(base, line)
		if _, err := os.Stat(target); err == nil {
			return target
		}
	}
	return ""
}

func relativeTo(base, path string) string {
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, path[2:])
		}
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Clean(filepath.Join(base, path))
}

// insideConfine compares resolved identities, so a symlink inside the root
// that points outside is judged by where it leads.
func insideConfine(confine, path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(confine, real)
	if err != nil {
		return false
	}
	return rel == "." || filepath.IsLocal(rel)
}

// confinedWorkFile reports whether a confined read may open the work tree
// file at path: the folder that holds it, followed through every link, lies
// inside the workspace. A file behind a link that leads elsewhere counts as
// missing. An unconfined call may open every file.
func confinedWorkFile(path string) bool {
	root := strings.TrimSpace(os.Getenv(gitConfinedEnv))
	if root == "" {
		return true
	}
	dir := filepath.Dir(path)
	if inside, ok := confinedFolders.Load(root + "\x00" + dir); ok {
		return inside.(bool)
	}
	confine, err := filepath.EvalSymlinks(root)
	inside := err == nil && insideConfine(confine, dir)
	confinedFolders.Store(root+"\x00"+dir, inside)
	return inside
}

// confinedFolders remembers the answer for a folder during one read.
var confinedFolders sync.Map

func confinedReadRefusal(verb, what, confine string) *ExecResult {
	message := fmt.Sprintf("fatal: %s reads through %s that reaches outside the workspace %s. Read this repository at the machine",
		verb, what, confine)
	return &ExecResult{ExitCode: 128, Stderr: message + "; nothing was changed\n"}
}
