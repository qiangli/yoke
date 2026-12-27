package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/memfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
)

// unsafePathError refuses a commit, or a patch if commit is zero, that holds
// a name which must not be written. Nothing has been changed when it is
// returned.
type unsafePathError struct {
	name   string
	cause  error
	commit plumbing.Hash
}

func (e *unsafePathError) Error() string {
	if e.commit.IsZero() {
		return fmt.Sprintf("error: invalid path %q: %v\nNothing was changed. Take this path out of the change, or fix what stands at it in the working tree, then run the command again", e.name, e.cause)
	}
	return fmt.Sprintf("error: invalid path %q: %v\nNothing was changed. This commit cannot be written to a working tree; list its names with: git ls-tree -r %s", e.name, e.cause, e.commit)
}

func (e *unsafePathError) Unwrap() error { return e.cause }

// unsafePathResult is the argv engine's result for an unsafePathError.
func unsafePathResult(err error) (*ExecResult, bool) {
	var unsafe *unsafePathError
	if !errors.As(err, &unsafe) {
		return nil, false
	}
	return &ExecResult{Stderr: unsafe.Error() + "\n", ExitCode: 128}, true
}

// pathRules asks go-git whether it would write a name. The rule is go-git's
// own: its worktree file system checks every name it is given, here over an
// empty tree in memory, so the answer depends on the name and on the
// repository's core.protectNTFS and core.protectHFS only.
type pathRules struct{ fs billy.Filesystem }

// newPathRules reads the settings from r; nil, outside a repository, stands
// for the defaults.
func newPathRules(r *gogit.Repository) (*pathRules, error) {
	cfg := config.NewConfig()
	if r != nil {
		var err error
		if cfg, err = r.Config(); err != nil {
			return nil, fmt.Errorf("config: %w", err)
		}
	}
	empty, err := gogit.Init(memory.NewStorage(), memfs.New())
	if err != nil {
		return nil, fmt.Errorf("path rules: %w", err)
	}
	own, err := empty.Config()
	if err != nil {
		return nil, fmt.Errorf("path rules: %w", err)
	}
	own.Core.ProtectNTFS, own.Core.ProtectHFS = cfg.Core.ProtectNTFS, cfg.Core.ProtectHFS
	if err := empty.SetConfig(own); err != nil {
		return nil, fmt.Errorf("path rules: %w", err)
	}
	wt, err := empty.Worktree()
	if err != nil {
		return nil, fmt.Errorf("path rules: %w", err)
	}
	return &pathRules{fs: wt.Filesystem}, nil
}

func (p *pathRules) check(name string, mode filemode.FileMode) error {
	if name == "" || path.IsAbs(name) || path.Clean(name) != name {
		return errors.New("not a plain relative path")
	}
	// The rule for names in a tree, then the rule for names on disk.
	if _, err := (&object.Tree{}).FindEntry(name); err != nil &&
		!errors.Is(err, object.ErrEntryNotFound) && !errors.Is(err, object.ErrDirectoryNotFound) {
		return err
	}
	if _, err := p.fs.Lstat(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if mode == filemode.Symlink {
		if err := p.fs.Symlink("target", name); err != nil {
			return err
		}
		return p.fs.Remove(name)
	}
	return nil
}

// safePaths lists the paths that differ between two trees, by name. It
// refuses the whole commit if one of them must not be written, so callers
// use it before they change anything.
func safePaths(r *gogit.Repository, root string, from, to *object.Tree, commit plumbing.Hash) ([]checkoutPath, error) {
	rules, err := newPathRules(r)
	if err != nil {
		return nil, err
	}
	changes, err := object.DiffTree(from, to)
	if err != nil {
		if unsafe := findUnsafeName(r, rules, to, "", commit); unsafe != nil {
			return nil, unsafe
		}
		return nil, fmt.Errorf("compare %s: %w", commit, err)
	}
	byName := map[string]*checkoutPath{}
	at := func(name string) *checkoutPath {
		if byName[name] == nil {
			byName[name] = &checkoutPath{name: name}
		}
		return byName[name]
	}
	for _, c := range changes {
		if c.From != (object.ChangeEntry{}) {
			at(c.From.Name).from = &c.From.TreeEntry
		}
		if c.To != (object.ChangeEntry{}) {
			at(c.To.Name).to = &c.To.TreeEntry
		}
	}
	paths := make([]checkoutPath, 0, len(byName))
	for _, p := range byName {
		paths = append(paths, *p)
	}
	sort.Slice(paths, func(i, j int) bool { return paths[i].name < paths[j].name })

	var writes []string
	for _, p := range paths {
		mode := filemode.Regular
		if p.to != nil {
			mode = p.to.Mode
			writes = append(writes, p.name)
		}
		if parent := nestedParent(root, p.name); parent != "" && (parent != p.name || mode != filemode.Submodule) {
			return nil, &unsafePathError{name: p.name, cause: fmt.Errorf("path belongs to a nested repository"), commit: commit}
		}
		if err := rules.check(p.name, mode); err != nil {
			return nil, &unsafePathError{name: p.name, cause: err, commit: commit}
		}
	}
	if name, file := fileAndDirectory(root, writes); name != "" {
		return nil, &unsafePathError{name: name, cause: fmt.Errorf("%q is also a file", file), commit: commit}
	}
	if err := newEOLFilter(r, root).checkoutAttributes(to, writes); err != nil {
		return nil, err
	}
	return paths, nil
}

// fileAndDirectory finds a path to write whose parent is written as a file.
func fileAndDirectory(root string, writes []string) (name, file string) {
	key := func(name string) string { return name }
	if ignoresCase(root) {
		key = strings.ToLower
	}
	files := map[string]string{}
	for _, name := range writes {
		files[key(name)] = name
	}
	for _, name := range writes {
		for dir, _ := parentOf(name); dir != ""; dir, _ = parentOf(dir) {
			if file, ok := files[key(dir)]; ok {
				return name, file
			}
		}
	}
	return "", ""
}

// errPathIsSymlink is the cause when a plain file is expected at a symlink.
// Callers that know the change is about the link itself leave it to host git.
var errPathIsSymlink = errors.New("it is a symbolic link")

// checkPatchPaths refuses a change to plain files, such as a patch, before
// its first write if a path must not be written or leads through a symlink.
// names are all paths it reads, writes or removes; writes those it writes.
func checkPatchPaths(r *gogit.Repository, root string, names, writes []string) error {
	rules, err := newPathRules(r)
	if err != nil {
		return err
	}
	for _, name := range names {
		if nestedWorktreePath(root, name) {
			return &unsafePathError{name: name, cause: errors.New("path belongs to a nested repository")}
		}
		err := rules.check(name, filemode.Regular)
		if err == nil {
			if link := symlinkedParent(root, name); link != "" {
				err = fmt.Errorf("it is beyond the symbolic link %q", link)
			} else if info, serr := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); serr == nil && info.Mode()&fs.ModeSymlink != 0 {
				err = errPathIsSymlink
			}
		}
		if err != nil {
			return &unsafePathError{name: name, cause: err}
		}
	}
	if name, file := fileAndDirectory(root, writes); name != "" {
		return &unsafePathError{name: name, cause: fmt.Errorf("%q is also a file", file)}
	}
	return nil
}

// writeFile replaces the file at name, keeping its permissions if it has
// some.
func writeFile(root, name string, data []byte) error {
	perm := fs.FileMode(0o666)
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
	kept := err == nil && info.Mode().IsRegular()
	if kept {
		perm = info.Mode().Perm()
	}
	full, err := prepareWrite(root, name)
	if err != nil {
		return err
	}
	if err := os.WriteFile(full, data, perm); err != nil {
		return err
	}
	if kept {
		return os.Chmod(full, perm)
	}
	return nil
}

// safePathsBetween is safePaths for two commits.
func safePathsBetween(r *gogit.Repository, root string, a, b plumbing.Hash) ([]checkoutPath, error) {
	var trees [2]*object.Tree
	for i, hash := range []plumbing.Hash{a, b} {
		commit, err := r.CommitObject(hash)
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", hash, err)
		}
		if trees[i], err = commit.Tree(); err != nil {
			return nil, fmt.Errorf("tree %s: %w", hash, err)
		}
	}
	return safePaths(r, root, trees[0], trees[1], b)
}

// findUnsafeName names the entry that keeps go-git from reading a tree.
func findUnsafeName(r *gogit.Repository, rules *pathRules, tree *object.Tree, prefix string, commit plumbing.Hash) error {
	seen := map[string]bool{}
	for _, e := range tree.Entries {
		name := prefix + e.Name
		err := rules.check(name, e.Mode)
		if err == nil && seen[e.Name] {
			err = errors.New("the tree lists this name twice")
		}
		if err != nil {
			return &unsafePathError{name: name, cause: err, commit: commit}
		}
		seen[e.Name] = true
		if e.Mode != filemode.Dir {
			continue
		}
		sub, err := object.GetTree(r.Storer, e.Hash)
		if err != nil {
			return nil // a missing object, not a name
		}
		if err := findUnsafeName(r, rules, sub, name+"/", commit); err != nil {
			return err
		}
	}
	return nil
}

// ignoresCase reports whether root's file system treats names that differ in
// case as one.
func ignoresCase(root string) bool {
	lower, err := os.Lstat(filepath.Join(root, ".git"))
	if err != nil {
		return true
	}
	upper, err := os.Lstat(filepath.Join(root, ".GIT"))
	return err == nil && os.SameFile(lower, upper)
}

// symlinkedParent returns the parent directory of name that is a symlink on
// disk, or "".
func symlinkedParent(root, name string) string {
	link := ""
	for dir, _ := parentOf(name); dir != ""; dir, _ = parentOf(dir) {
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir))); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			link = dir
		}
	}
	return link
}

// refuseSymlinkedParents fails if a path to write lies behind a symlink that
// the same change does not remove.
func refuseSymlinkedParents(root string, paths []checkoutPath) error {
	removed := map[string]bool{}
	for _, p := range paths {
		if p.to == nil {
			removed[p.name] = true
		}
	}
	for _, p := range paths {
		if p.to == nil {
			continue
		}
		if link := symlinkedParent(root, p.name); link != "" && !removed[link] {
			return fmt.Errorf("%s is a symbolic link where the merge needs a directory for %s; move or remove the link first", link, p.name)
		}
	}
	return nil
}

// prepareWrite makes the parent directory of name and clears a file or
// symlink at name, so that the caller creates a new file in its place.
func prepareWrite(root, name string) (string, error) {
	if nestedWorktreePath(root, name) {
		return "", fmt.Errorf("path %s belongs to a nested repository", name)
	}
	if link := symlinkedParent(root, name); link != "" {
		return "", fmt.Errorf("write %s: %s is a symbolic link", name, link)
	}
	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", fmt.Errorf("mkdir for %s: %w", name, err)
	}
	if info, err := os.Lstat(full); err == nil && !info.IsDir() {
		if err := os.Remove(full); err != nil {
			return "", fmt.Errorf("replace %s: %w", name, err)
		}
	}
	return full, nil
}

// removeTracked removes a tracked file and the directories it leaves empty.
// A path behind a symlink is gone already.
func removeTracked(root, name string) error {
	if nestedWorktreePath(root, name) {
		return fmt.Errorf("path %s belongs to a nested repository", name)
	}
	if symlinkedParent(root, name) != "" {
		return nil
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(name))); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	removeEmptyParents(root, name)
	return nil
}
