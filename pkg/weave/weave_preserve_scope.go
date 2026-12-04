package weave

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// The preservation commit (maybeAutoCommitAs) is made by the WRAPPER, not the
// worker, so it must only record what is unambiguously the worker's run
// output. It used to `git add -A`, which swept every untracked file in the
// workspace — including a manager-only notes file that the brief told the
// worker never to commit (ClassGo sprint 743: the manager had to rewrite the
// branch). Untracked evidence files a sprint keeps OUT of the tree on purpose
// (`.s757-gate.json`, read by the verify command) were equally at risk.
//
// So the preserve commit now stages:
//
//   - every change to a TRACKED path (`git add -u`): that is the story scope
//     by construction — the repo already owns those files;
//   - untracked files NOT matched by the preserve exclude list.
//
// Excluded untracked files are left exactly where they are on disk; nothing
// is deleted. A newly-added excluded path that is already in the index is
// unstaged (kept on disk) so a stray `git add -A` cannot smuggle it through
// the wrapper's commit either. Paths the repo already tracks are never
// excluded: the list only governs what weave ADDS.

// weavePreserveIgnoreFile is the per-repo exclude list, read from the
// workspace root. One pattern per line, `#` comments, gitignore-like globs:
// a pattern without `/` matches the basename at any depth; one with `/`
// matches the slash path from the root; a trailing `/` matches a directory
// and everything under it.
const weavePreserveIgnoreFile = ".weaveignore"

// weaveDefaultPreserveExcludes are excluded in every workspace: operator and
// manager notes, and per-sprint untracked gate evidence.
var weaveDefaultPreserveExcludes = []string{
	"*NOTES*",
	".s[0-9]*-gate.json",
	weavePreserveIgnoreFile,
}

// weavePreserveExcludes returns the defaults plus the workspace's
// .weaveignore patterns.
func weavePreserveExcludes(workspace string) []string {
	pats := append([]string(nil), weaveDefaultPreserveExcludes...)
	b, err := os.ReadFile(filepath.Join(workspace, weavePreserveIgnoreFile))
	if err != nil {
		return pats
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pats = append(pats, line)
	}
	return pats
}

// weavePreserveExcluded reports whether the slash-separated, root-relative
// path rel matches any pattern.
func weavePreserveExcluded(rel string, pats []string) bool {
	rel = strings.TrimPrefix(filepath.ToSlash(rel), "./")
	base := path.Base(rel)
	for _, p := range pats {
		p = strings.TrimPrefix(strings.TrimSpace(p), "/")
		if p == "" {
			continue
		}
		if strings.HasSuffix(p, "/") {
			dir := strings.TrimSuffix(p, "/")
			if !strings.Contains(dir, "/") {
				// basename-style directory: any path component
				for _, comp := range strings.Split(path.Dir(rel), "/") {
					if ok, _ := path.Match(dir, comp); ok {
						return true
					}
				}
				continue
			}
			if rel == dir || strings.HasPrefix(rel, dir+"/") {
				return true
			}
			continue
		}
		if strings.Contains(p, "/") {
			if ok, _ := path.Match(p, rel); ok {
				return true
			}
			if strings.HasPrefix(rel, p+"/") {
				return true
			}
			continue
		}
		if ok, _ := path.Match(p, base); ok {
			return true
		}
	}
	return false
}

// weaveGitNULList runs a git command producing NUL-separated paths.
func weaveGitNULList(workspace string, args ...string) ([]string, error) {
	out, err := exec.Command(gitBin(), append([]string{"-C", workspace}, args...)...).Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// weaveStagePreserveScope stages the preservation commit's content (see the
// file comment) and reports whether anything is staged, plus the untracked
// paths it deliberately left out.
func weaveStagePreserveScope(workspace string) (staged bool, skipped []string, err error) {
	if out, err := exec.Command(gitBin(), "-C", workspace, "add", "-u").CombinedOutput(); err != nil {
		return false, nil, fmt.Errorf("git add -u: %w: %s", err, strings.TrimSpace(string(out)))
	}
	pats := weavePreserveExcludes(workspace)
	untracked, err := weaveGitNULList(workspace, "ls-files", "-z", "--others", "--exclude-standard")
	if err != nil {
		return false, nil, err
	}
	var include []string
	for _, p := range untracked {
		if weavePreserveExcluded(p, pats) {
			skipped = append(skipped, p)
			continue
		}
		include = append(include, p)
	}
	if len(include) > 0 {
		add := exec.Command(gitBin(), "-C", workspace, "add", "--pathspec-from-file=-", "--pathspec-file-nul")
		add.Env = append(os.Environ(), "GIT_LITERAL_PATHSPECS=1")
		add.Stdin = strings.NewReader(strings.Join(include, "\x00") + "\x00")
		if out, err := add.CombinedOutput(); err != nil {
			return false, skipped, fmt.Errorf("git add (preserve scope): %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	// A path the worker staged as NEW but that the exclude list names must not
	// ride the wrapper's commit either: unstage it, keep it on disk.
	added, err := weaveGitNULList(workspace, "diff", "--cached", "--name-only", "-z", "--diff-filter=A")
	if err != nil {
		return false, skipped, err
	}
	var unstage []string
	for _, p := range added {
		if weavePreserveExcluded(p, pats) {
			unstage = append(unstage, p)
		}
	}
	if len(unstage) > 0 {
		rm := exec.Command(gitBin(), "-C", workspace, "rm", "--cached", "-q", "--pathspec-from-file=-", "--pathspec-file-nul")
		rm.Env = append(os.Environ(), "GIT_LITERAL_PATHSPECS=1")
		rm.Stdin = strings.NewReader(strings.Join(unstage, "\x00") + "\x00")
		if out, err := rm.CombinedOutput(); err != nil {
			return false, skipped, fmt.Errorf("git rm --cached (preserve scope): %w: %s", err, strings.TrimSpace(string(out)))
		}
		skipped = append(skipped, unstage...)
	}
	// diff --cached --quiet: exit 1 means something is staged.
	q := exec.Command(gitBin(), "-C", workspace, "diff", "--cached", "--quiet", "--ignore-submodules=none")
	if err := q.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return true, skipped, nil
		}
		return false, skipped, fmt.Errorf("git diff --cached --quiet: %w", err)
	}
	return false, skipped, nil
}
