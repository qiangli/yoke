package git

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// checkoutConflict refuses a checkout that would overwrite local work.
// Nothing has been written when it is returned.
type checkoutConflict struct {
	unmerged         []string
	local            []string
	untracked        []string
	removedUntracked []string
}

func (e *checkoutConflict) Error() string {
	if len(e.unmerged) > 0 {
		return strings.Join(e.unmerged, ": needs merge\n") + ": needs merge\nerror: you need to resolve your current index first"
	}
	var b strings.Builder
	if len(e.local) > 0 {
		fmt.Fprintf(&b, "error: Your local changes to the following files would be overwritten by checkout:\n\t%s\nPlease commit your changes or stash them before you switch branches.\n", strings.Join(e.local, "\n\t"))
	}
	if len(e.untracked) > 0 {
		fmt.Fprintf(&b, "error: The following untracked working tree files would be overwritten by checkout:\n\t%s\nPlease move or remove them before you switch branches.\n", strings.Join(e.untracked, "\n\t"))
	}
	if len(e.removedUntracked) > 0 {
		fmt.Fprintf(&b, "error: The following untracked working tree files would be removed by checkout:\n\t%s\nPlease move or remove them before you switch branches.\n", strings.Join(e.removedUntracked, "\n\t"))
	}
	b.WriteString("Aborting")
	return b.String()
}

// checkoutPartial reports a write that failed part way. HEAD, the branches
// and the index are still the old ones, so every changed file shows up in
// status and the index can restore it.
type checkoutPartial struct {
	cause   error
	restore []string // tracked files that were changed or removed
	added   []string // files of the target that were created
}

func (e *checkoutPartial) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "error: checkout stopped part way: %v\nHEAD, the branches and the index were not changed.", e.cause)
	if len(e.added) > 0 {
		fmt.Fprintf(&b, "\nThese files may have been created; remove them:\n\t%s", strings.Join(e.added, "\n\t"))
	}
	if len(e.restore) > 0 {
		fmt.Fprintf(&b, "\nThese files may have changed; restore each with git checkout -- FILE:\n\t%s", strings.Join(e.restore, "\n\t"))
	}
	return b.String()
}

func (e *checkoutPartial) Unwrap() error { return e.cause }

// checkoutRefusal turns a refusal or a partial write into the result the
// argv engine reports; ok is false for any other error.
func checkoutRefusal(err error) (res *ExecResult, ok bool) {
	if res, ok := unsafePathResult(err); ok {
		return res, true
	}
	var conflict *checkoutConflict
	var partial *checkoutPartial
	if errors.As(err, &conflict) || errors.As(err, &partial) {
		return &ExecResult{Stderr: err.Error() + "\n", ExitCode: 1}, true
	}
	return nil, false
}

type checkoutPath struct {
	name     string
	from, to *object.TreeEntry // nil when absent on that side
}

// moveCheckout moves the index and the working tree from HEAD to target, then
// calls setRefs. It follows git's two-way merge: only paths that differ
// between the two commits are touched, and if one of them carries staged,
// unstaged or untracked work the whole checkout is refused before any write.
//
// go-git's Worktree.Checkout must not be used for this. Its non-force mode
// looks at unstaged changes only, so it overwrites staged ones, and it moves
// HEAD before it looks (umbrella todo 676ed25e).
func moveCheckout(repo *gogit.Repository, wt *gogit.Worktree, runHooks bool, target plumbing.Hash, setRefs func() error) error {
	if e := guardCheckoutTarget(runHooks, repo, wt.Filesystem.Root(), wt.Filesystem.Root(), target); e != nil {
		return e
	}
	root := wt.Filesystem.Root()
	idx, err := repo.Storer.Index()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	entries := make(map[string]*index.Entry, len(idx.Entries))
	conflict := &checkoutConflict{}
	for _, e := range idx.Entries {
		if e.Stage != 0 { // go-git calls 1 "Merged"; a merged entry has 0
			if n := len(conflict.unmerged); n == 0 || conflict.unmerged[n-1] != e.Name {
				conflict.unmerged = append(conflict.unmerged, e.Name)
			}
		}
		entries[e.Name] = e
	}
	if len(conflict.unmerged) > 0 {
		return conflict
	}

	paths, err := checkoutPaths(repo, wt, target)
	if err != nil {
		return err
	}
	status, err := worktreeStatus(wt)
	if err != nil {
		return fmt.Errorf("status: %w", err)
	}

	var removes, writes []checkoutPath
	removed := map[string]bool{}
	for _, p := range paths {
		e := entries[p.name]
		if entryIs(e, p.to) {
			if e == nil {
				if s := status[p.name]; s != nil && s.Worktree == gogit.Untracked {
					conflict.removedUntracked = append(conflict.removedUntracked, p.name)
				}
			}
			continue // the index already holds the target's version
		}
		if !entryIs(e, p.from) {
			conflict.local = append(conflict.local, p.name)
			continue
		}
		// A submodule's own checkout is never touched, so a moved one is
		// not lost. A file missing from the working tree is not work.
		if e != nil && e.Mode != filemode.Submodule {
			if s := status[p.name]; s != nil && s.Worktree != gogit.Unmodified && s.Worktree != gogit.Deleted {
				conflict.local = append(conflict.local, p.name)
				continue
			}
		}
		if p.to == nil {
			removes = append(removes, p)
			removed[p.name] = true
		} else {
			writes = append(writes, p)
		}
	}
	writes, err = preserveMissingDescendants(root, writes, entries, status, removed)
	if err != nil {
		return err
	}
	for _, p := range append(append([]checkoutPath(nil), removes...), writes...) {
		if err := checkoutObstacles(root, p, entries, status, removed, conflict); err != nil {
			return err
		}
	}
	if len(conflict.local)+len(conflict.untracked)+len(conflict.removedUntracked) > 0 {
		conflict.local, conflict.untracked = sortedUnique(conflict.local), sortedUnique(conflict.untracked)
		return conflict
	}
	for _, p := range writes {
		if p.to.Mode != filemode.Submodule {
			if err := objectPresent(repo, p.to.Hash); err != nil {
				return fmt.Errorf("object %s for %s: %w", p.to.Hash, p.name, err)
			}
		}
	}

	partial := &checkoutPartial{}
	stopped := func(err error) error {
		partial.cause = err
		return partial
	}
	for _, p := range removes {
		full := filepath.Join(root, filepath.FromSlash(p.name))
		if info, err := os.Lstat(full); err != nil || symlinkedParent(root, p.name) != "" || (info.IsDir() && p.from.Mode != filemode.Submodule) {
			continue // the tracked file is gone already; leave what replaced it
		}
		if p.from.Mode == filemode.Submodule {
			_ = os.Remove(full) // only an empty one goes, as in git
		} else {
			partial.restore = append(partial.restore, p.name)
			if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return stopped(err)
			}
		}
		removeEmptyParents(root, p.name)
	}
	sizes := make(map[string]int64, len(writes))
	for _, p := range writes {
		full := filepath.Join(root, filepath.FromSlash(p.name))
		if p.to.Mode == filemode.Submodule {
			if err := os.MkdirAll(full, 0o755); err != nil {
				return stopped(err)
			}
			continue
		}
		if e := entries[p.name]; e != nil && e.SkipWorktree {
			continue
		}
		if p.from != nil {
			partial.restore = append(partial.restore, p.name)
		} else {
			partial.added = append(partial.added, p.name)
		}
		// Replace the directory entry: writing through it would follow a
		// symlink or change every hard link.
		if err := removeForWrite(full); err != nil {
			return stopped(err)
		}
		size, err := writeBlobToWorktree(repo, root, p.name, *p.to)
		if err != nil {
			return stopped(err)
		}
		sizes[p.name] = size
	}

	for _, p := range removes {
		if _, err := idx.Remove(p.name); err != nil && !errors.Is(err, index.ErrEntryNotFound) {
			return stopped(err)
		}
	}
	now := time.Now()
	written := make([]string, 0, len(writes))
	for _, p := range writes {
		e := entries[p.name]
		if e == nil {
			e = idx.Add(p.name)
			e.CreatedAt = now
		}
		e.Hash, e.Mode, e.Size, e.ModifiedAt = p.to.Hash, p.to.Mode, uint32(sizes[p.name]), now
		written = append(written, p.name)
	}
	if _, err := newEOLFilter(repo, root).convertEntries(idx, written); err != nil {
		return stopped(err)
	}
	if err := repo.Storer.SetIndex(idx); err != nil {
		return stopped(fmt.Errorf("write index: %w", err))
	}
	if err := setRefs(); err != nil {
		return stopped(fmt.Errorf("publish checkout refs after writing index: %w", err))
	}
	return nil
}

// checkoutPaths lists the paths that differ between HEAD and target, or
// refuses a target that must not be written. A clone
// made with --no-checkout has no index file yet: there every path is new.
func checkoutPaths(repo *gogit.Repository, wt *gogit.Worktree, target plumbing.Hash) ([]checkoutPath, error) {
	to, err := repo.CommitObject(target)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w", target, err)
	}
	toTree, err := to.Tree()
	if err != nil {
		return nil, fmt.Errorf("tree %s: %w", target, err)
	}
	fromTree := &object.Tree{}
	_, statErr := os.Stat(repoIndexPath(repo, wt))
	head, err := repo.Head()
	switch {
	case errors.Is(err, plumbing.ErrReferenceNotFound), errors.Is(statErr, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("HEAD: %w", err)
	default:
		from, err := repo.CommitObject(head.Hash())
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", head.Hash(), err)
		}
		if fromTree, err = from.Tree(); err != nil {
			return nil, fmt.Errorf("tree %s: %w", head.Hash(), err)
		}
	}
	return safePaths(repo, wt.Filesystem.Root(), fromTree, toTree, target)
}

func entryIs(e *index.Entry, te *object.TreeEntry) bool {
	if e == nil || te == nil {
		return e == nil && te == nil
	}
	regular := func(m filemode.FileMode) filemode.FileMode {
		if m == filemode.Deprecated {
			return filemode.Regular
		}
		return m
	}
	return e.Hash == te.Hash && regular(e.Mode) == regular(te.Mode)
}

// A missing indexed descendant still carries staged content. When its
// directory is absent, Git carries that index directory across a two-way
// checkout even if the incoming tree adds a file there.
func preserveMissingDescendants(root string, paths []checkoutPath, entries map[string]*index.Entry, status gogit.Status, removed map[string]bool) ([]checkoutPath, error) {
	missing := map[string]bool{}
	for name, state := range status {
		if state.Worktree != gogit.Deleted || entries[name] == nil || removed[name] {
			continue
		}
		for p, ok := parentOf(name); ok && !missing[p]; p, ok = parentOf(p) {
			missing[p] = true
		}
	}
	kept := paths[:0]
	for _, p := range paths {
		if p.to != nil && missing[p.name] {
			if _, err := os.Lstat(filepath.Join(root, p.name)); !os.IsNotExist(err) {
				return nil, fmt.Errorf("cannot replace %q over staged descendants", p.name)
			}
			continue
		}
		kept = append(kept, p)
	}
	return kept, nil
}

// checkoutObstacles records what stands where p must be written or removed and
// is not itself removed by this checkout. As in git, an ignored file at exactly that
// path is replaced; ignored files are otherwise kept, by refusing.
func checkoutObstacles(root string, p checkoutPath, entries map[string]*index.Entry, status gogit.Status, removed map[string]bool, conflict *checkoutConflict) error {
	if e := entries[p.name]; e != nil && e.AssumeValid {
		return fmt.Errorf("cannot update assume-unchanged path %q", p.name)
	}
	block := func(name string) {
		if entries[name] != nil {
			conflict.local = append(conflict.local, name)
		} else {
			conflict.untracked = append(conflict.untracked, name)
		}
	}
	for dir, _ := parentOf(p.name); dir != ""; dir, _ = parentOf(dir) {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir)))
		if err == nil && !info.IsDir() && !removed[dir] {
			if p.to != nil { // a file below it that must go is gone already
				block(dir)
			}
			return nil
		}
	}
	full := filepath.Join(root, filepath.FromSlash(p.name))
	info, err := os.Lstat(full)
	if err != nil {
		return nil // absent, or below a file this checkout removes
	}
	if !info.IsDir() {
		if p.from != nil {
			return nil
		}
		if s := status[p.name]; (s != nil && s.Worktree == gogit.Untracked) || inNestedRepo(root, p.name) {
			block(p.name)
			return nil
		}
		// Where names ignore case, the file may be another name's work.
		for name, s := range status {
			if name != p.name && !removed[name] && s.Worktree != gogit.Unmodified && strings.EqualFold(name, p.name) {
				if other, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err == nil && os.SameFile(info, other) {
					block(name)
				}
			}
		}
		return nil
	}
	if p.to != nil && p.to.Mode == filemode.Submodule || p.to == nil && p.from.Mode == filemode.Submodule {
		return nil // a submodule's own checkout is left in place
	}
	return filepath.WalkDir(full, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if name := filepath.ToSlash(rel); !removed[name] {
			block(name)
		}
		return nil
	})
}

// inNestedRepo reports whether name lies in another repository's checkout,
// whose files the status of this one does not list.
func inNestedRepo(root, name string) bool {
	for dir, _ := parentOf(name); dir != ""; dir, _ = parentOf(dir) {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir), ".git")); err == nil {
			return true
		}
	}
	return false
}

func parentOf(name string) (dir string, ok bool) {
	i := strings.LastIndexByte(name, '/')
	if i < 0 {
		return "", false
	}
	return name[:i], true
}

// removeForWrite clears path for a new file: a file or symlink, or a
// directory tree that holds no files.
func removeForWrite(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		children, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		for _, c := range children {
			if !c.IsDir() {
				return fmt.Errorf("%s is not empty", path)
			}
			if err := removeForWrite(filepath.Join(path, c.Name())); err != nil {
				return err
			}
		}
	}
	return os.Remove(path)
}

func sortedUnique(names []string) []string {
	sort.Strings(names)
	out := names[:0]
	for i, n := range names {
		if i == 0 || n != names[i-1] {
			out = append(out, n)
		}
	}
	return out
}
