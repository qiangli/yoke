package git

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
)

// This file implements `clean -fd/-n`: removal of untracked files and
// folders below the current one. As in git, tracked and ignored files and
// repositories inside the tree are kept, and so is each folder that holds one.
// Only files that were looked at one by one are deleted; a folder goes when it
// is empty.

func nativeClean(_ context.Context, dir string, args []string) (*ExecResult, error) {
	force := false
	dryRun := false
	includeDirs := false
	quiet := false
	var pathspecs []string
	dashDash := false
	for _, a := range args {
		// Single-dash bundles (-fd, -dn) expand letter by letter.
		// A lone "-" is never silently swallowed.
		if a == "-" {
			return nil, ErrUnsupported
		}
		if !dashDash && strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") {
			for _, c := range a[1:] {
				switch c {
				case 'f':
					force = true
				case 'n':
					dryRun = true
				case 'd':
					includeDirs = true
				case 'q':
					quiet = true
				default:
					// -x/-X/-e/-i and everything else: loud, never guessed.
					return nil, ErrUnsupported
				}
			}
			continue
		}
		switch {
		case a == "--":
			dashDash = true
		case a == "--force":
			force = true
		case a == "--dry-run":
			dryRun = true
		case a == "--quiet":
			quiet = true
		case strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			pathspecs = append(pathspecs, a)
		}
	}
	if !force && !dryRun {
		return &ExecResult{
			Stderr:   "fatal: clean.requireForce defaults to true and neither -i, -n, nor -f given; refusing to clean\n",
			ExitCode: 128,
		}, nil
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	w, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	root := w.Filesystem.Root()
	st, err := worktreeStatus(w)
	if err != nil {
		return nil, ErrUnsupported
	}

	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, ErrUnsupported
	}
	c := &cleaner{root: root, tracked: map[string]bool{}, trackedDirs: map[string]bool{}, status: st, dirs: includeDirs, dryRun: dryRun, quiet: quiet}
	for _, e := range idx.Entries {
		c.tracked[e.Name] = true
		for d, _ := parentOf(e.Name); d != "" && !c.trackedDirs[d]; d, _ = parentOf(d) {
			c.trackedDirs[d] = true
		}
	}
	c.prefix = filepath.ToSlash(relToRepoRoot(root, dir, "."))
	if c.prefix == "." {
		c.prefix = ""
	}
	for _, spec := range pathspecs {
		if strings.ContainsAny(spec, "*?[\\") || strings.HasPrefix(spec, ":") || filepath.IsAbs(spec) {
			return nil, ErrUnsupported // a pattern or an absolute path: refused, never guessed
		}
		name := filepath.ToSlash(relToRepoRoot(root, dir, filepath.FromSlash(spec)))
		if name == ".." || strings.HasPrefix(name, "../") {
			return &ExecResult{Stderr: fmt.Sprintf("fatal: %s: '%s' is outside repository at '%s'\n", spec, spec, root), ExitCode: 128}, nil
		}
		if name == "." {
			name = ""
		}
		c.specs = append(c.specs, name)
	}
	start := c.prefix
	if len(c.specs) > 0 {
		start = ""
	} else if start != "" && !includeDirs && !c.trackedDirs[start] {
		return &ExecResult{}, nil // inside an untracked folder: needs -d
	}
	if err := c.walk(start); err != nil {
		return nil, fmt.Errorf("clean: %w", err)
	}
	return &ExecResult{Stdout: c.out.String()}, nil
}

type cleaner struct {
	root, prefix         string
	specs                []string // from the root; "" is everything
	tracked, trackedDirs map[string]bool
	status               gogit.Status
	dirs, dryRun, quiet  bool
	out                  strings.Builder
}

func (c *cleaner) full(name string) string { return filepath.Join(c.root, filepath.FromSlash(name)) }

func (c *cleaner) untracked(name string) bool {
	s := c.status[name]
	return !c.tracked[name] && s != nil && s.Worktree == gogit.Untracked
}

func (c *cleaner) nested(dir string) bool {
	_, err := os.Lstat(filepath.Join(c.full(dir), ".git"))
	return err == nil
}

// wanted reports whether name is asked for, and whether something below it is.
func (c *cleaner) wanted(name string) (all, below bool) {
	if len(c.specs) == 0 {
		return true, true
	}
	for _, s := range c.specs {
		if s == "" || name == s || strings.HasPrefix(name, s+"/") {
			return true, true
		}
		below = below || strings.HasPrefix(s, name+"/")
	}
	return false, below
}

func (c *cleaner) say(verb, dry, name string) {
	if c.quiet {
		return
	}
	if c.dryRun {
		verb = dry
	}
	slash := ""
	if strings.HasSuffix(name, "/") {
		slash = "/"
	}
	rel, err := filepath.Rel(c.full(c.prefix), c.full(name))
	if err != nil {
		rel = name
	}
	fmt.Fprintf(&c.out, "%s %s%s\n", verb, filepath.ToSlash(rel), slash)
}

func (c *cleaner) remove(name string) error {
	if c.dryRun {
		return nil
	}
	if err := os.Remove(c.full(name)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// walk cleans below dir, which itself stays.
func (c *cleaner) walk(dir string) error {
	entries, err := os.ReadDir(c.full(dir))
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		all, below := c.wanted(name)
		if e.Name() == ".git" || c.tracked[name] || !all && !below {
			continue
		}
		if !e.IsDir() {
			if all && c.untracked(name) {
				c.say("Removing", "Would remove", name)
				if err := c.remove(name); err != nil {
					return err
				}
			}
			continue
		}
		if !c.trackedDirs[name] {
			if c.nested(name) || len(c.specs) == 0 && !c.dirs {
				continue
			}
			if all && !c.keeps(name) {
				_, gone, err := c.removeDir(name)
				if err != nil {
					return err
				}
				for _, g := range gone {
					c.say("Removing", "Would remove", g)
				}
				continue
			}
		}
		if err := c.walk(name); err != nil {
			return err
		}
	}
	return nil
}

// keeps reports whether an untracked folder holds an ignored file. What
// cannot be read counts as one.
func (c *cleaner) keeps(dir string) bool {
	entries, err := os.ReadDir(c.full(dir))
	if err != nil {
		return true
	}
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		if e.IsDir() {
			if !c.nested(name) && c.keeps(name) {
				return true
			}
		} else if !c.untracked(name) {
			return true
		}
	}
	return false
}

// removeDir removes an untracked folder except the repositories in it. It
// returns whether the folder is gone and what to name as removed.
func (c *cleaner) removeDir(dir string) (bool, []string, error) {
	entries, err := os.ReadDir(c.full(dir))
	if err != nil {
		return false, nil, err
	}
	gone := true
	var names []string
	for _, e := range entries {
		name := path.Join(dir, e.Name())
		switch {
		case e.IsDir() && c.nested(name):
			c.say("Skipping repository", "Would skip repository", name)
			gone = false
		case e.IsDir():
			ok, sub, err := c.removeDir(name)
			if err != nil {
				return false, nil, err
			}
			gone = gone && ok
			names = append(names, sub...)
		default:
			if err := c.remove(name); err != nil {
				return false, nil, err
			}
			names = append(names, name)
		}
	}
	if !gone {
		return false, names, nil
	}
	return true, []string{dir + "/"}, c.remove(dir)
}

// pathspecMatch reports whether path falls under any of the specs (exact
// file or directory prefix).
func pathspecMatch(specs []string, path string) bool {
	for _, s := range specs {
		if path == s || strings.HasPrefix(path, s+"/") {
			return true
		}
	}
	return false
}
