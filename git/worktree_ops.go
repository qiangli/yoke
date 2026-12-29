package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// ResetMode mirrors git's reset flavors.
type ResetMode string

const (
	ResetSoft  ResetMode = "soft"  // move HEAD only
	ResetMixed ResetMode = "mixed" // move HEAD + reset index (default)
	ResetHard  ResetMode = "hard"  // move HEAD + reset index + working tree
)

// ResetOpts configures a Reset call.
type ResetOpts struct {
	RepoPath string
	Mode     ResetMode
	Commit   string // revision to reset to; empty = HEAD
}

// Reset implements `git reset [--soft|--mixed|--hard] [commit]`.
// Untracked and ignored files are kept, as real git keeps them.
func Reset(opts ResetOpts) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if opts.Mode == "" {
		opts.Mode = ResetMixed
	}
	var mode gogit.ResetMode
	switch opts.Mode {
	case ResetSoft:
		mode = gogit.SoftReset
	case ResetMixed:
		mode = gogit.MixedReset
	case ResetHard:
		mode = gogit.HardReset
	default:
		return nil, fmt.Errorf("reset: unknown mode %q", opts.Mode)
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	if err := rememberCommandTip(r); err != nil {
		return nil, err
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	target := opts.Commit
	if target == "" {
		target = "HEAD"
	}
	commit, err := resolveCommit(r, target)
	if err != nil {
		return nil, err
	}
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	err = resetTo(r, w, commit, mode)
	if err != nil {
		return nil, fmt.Errorf("reset: %w", err)
	}
	first := strings.SplitN(commit.Message, "\n", 2)[0]
	return &Result{Success: true, Message: fmt.Sprintf("HEAD is now at %s %s", shortHash(commit.Hash), first)}, nil
}

// errSoftInMerge refuses a soft reset that would leave half a merge behind.
var errSoftInMerge = errors.New("Cannot do a soft reset in the middle of a merge.")

// resetTo resets to commit in mode. A mixed or hard reset gives up a merge in
// progress.
func resetTo(r *gogit.Repository, w *gogit.Worktree, commit *object.Commit, mode gogit.ResetMode) error {
	root := w.Filesystem.Root()
	switch mode {
	case gogit.HardReset:
		return hardReset(r, w, commit)
	case gogit.SoftReset:
		if mergeInProgress(root) {
			return errSoftInMerge
		}
	}
	if err := w.Reset(&gogit.ResetOptions{Mode: mode, Commit: commit.Hash}); err != nil {
		return err
	}
	if mode != gogit.SoftReset {
		endOperation(root)
	}
	return nil
}

// hardReset moves HEAD, the index and the tracked files to commit. Every hard
// reset and forced checkout goes through it: go-git's own hard reset, given no
// file list, deletes each file that is not in the commit, untracked and
// ignored ones with it.
//
// As in git, an untracked file or folder stays, unless it stands exactly
// where the commit has a file or a folder.
func hardReset(r *gogit.Repository, w *gogit.Worktree, commit *object.Commit) error {
	ref, err := r.Reference(plumbing.HEAD, false)
	if err != nil {
		return err
	}
	name := ref.Name()
	if ref.Type() == plumbing.SymbolicReference {
		name = ref.Target()
	}
	return hardResetThen(r, w, commit, func() error { return r.Storer.SetReference(plumbing.NewHashReference(name, commit.Hash)) })
}

func hardResetThen(r *gogit.Repository, w *gogit.Worktree, commit *object.Commit, move func() error) (retErr error) {
	tree, err := commit.Tree()
	if err != nil {
		return fmt.Errorf("tree %s: %w", commit.Hash, err)
	}
	if err := hardResetTree(r, w, tree); err != nil {
		return err
	}
	if err := move(); err != nil {
		return err
	}
	endOperation(w.Filesystem.Root())
	return nil
}
func hardResetTree(r *gogit.Repository, w *gogit.Worktree, tree *object.Tree) (retErr error) {
	idx, err := r.Storer.Index()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	root := w.Filesystem.Root()
	// Every path is checked before HEAD moves or anything is removed.
	paths, err := safePaths(r, root, &object.Tree{}, tree, tree.Hash)
	if err != nil {
		return err
	}
	files := make([]string, 0, len(idx.Entries)+len(paths))
	var links []string
	for _, e := range idx.Entries {
		if parent := nestedParent(root, e.Name); parent != "" {
			if parent == e.Name && e.Mode == filemode.Submodule {
				links = append(links, e.Name)
				continue
			}
			return fmt.Errorf("path %s belongs to a nested repository", e.Name)
		}
		full := filepath.Join(root, e.Name)
		if fi, err := os.Lstat(full); err == nil && fi.IsDir() && symlinkedParent(root, e.Name) == "" {
			if err := guardNestedRepositories(full, "reset"); err != nil {
				return err
			}
		}
		files = append(files, e.Name)
	}
	var inTheWay []string
	var fileLinks []string
	linksOff := linksDisabled(r)
	for _, p := range paths {
		if p.to.Mode != filemode.Submodule {
			if err := objectPresent(r, p.to.Hash); err != nil {
				return fmt.Errorf("object for %s: %w", p.name, err)
			}
		}
		if p.to.Mode == filemode.Submodule && nestedWorktreePath(root, p.name) {
			links = append(links, p.name)
			continue
		}
		files = append(files, p.name)
		if p.to.Mode == filemode.Symlink && linksOff {
			fileLinks = append(fileLinks, p.name)
		}
		if symlinkedParent(root, p.name) != "" {
			continue // the reset replaces the link
		}
		for dir, _ := parentOf(p.name); dir != ""; dir, _ = parentOf(dir) {
			if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir))); err == nil && !info.IsDir() {
				inTheWay = append(inTheWay, dir)
			}
		}
		if info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p.name))); err == nil && info.IsDir() && p.to.Mode != filemode.Submodule {
			if e := guardNestedRepositories(filepath.Join(root, p.name), "reset"); e != nil {
				return e
			}
			inTheWay = append(inTheWay, p.name)
		}
	}
	if len(fileLinks) > 0 {
		exclude := make(map[string]bool, len(fileLinks))
		for _, name := range fileLinks {
			exclude[name] = true
		}
		filtered := files[:0]
		for _, name := range files {
			if !exclude[name] {
				filtered = append(filtered, name)
			}
		}
		files = filtered
	}
	opts := &gogit.ResetOptions{Mode: gogit.HardReset, Commit: tree.Hash, Files: files}
	if len(files) == 0 {
		// Nothing is tracked on either side, and an empty list means all.
		opts.Mode = gogit.MixedReset
	}
	defer func() {
		if retErr != nil {
			retErr = fmt.Errorf("%w (index and worktree paths possibly changed: %v)", retErr, files)
		}
	}()
	for _, name := range inTheWay {
		if err := os.RemoveAll(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			return fmt.Errorf("make room for %s: %w", name, err)
		}
	}
	// Populated gitlinks only participate in the index reset.
	if len(links) > 0 {
		if err := w.ResetTreeFiles(tree, &gogit.ResetOptions{Mode: gogit.MixedReset, Files: links}); err != nil {
			return err
		}
	}
	if err := w.ResetTreeFiles(tree, opts); err != nil {
		return err
	}
	if len(fileLinks) > 0 {
		if err := w.ResetTreeFiles(tree, &gogit.ResetOptions{Mode: gogit.MixedReset, Files: fileLinks}); err != nil {
			return err
		}
		idx, err := r.Storer.Index()
		if err != nil {
			return err
		}
		for _, name := range fileLinks {
			e, err := idx.Entry(name)
			if err != nil {
				return err
			}
			if err := checkoutBlob(r, root, name, e.Hash, e.Mode); err != nil {
				return err
			}
		}
	}
	if err := convertCheckout(r, root, nil); err != nil {
		return err
	}

	return nil
}

// RmOptions configures an Rm call.
type RmOptions struct {
	RepoPath  string
	Paths     []string
	Cached    bool // remove from the index only, keep the file on disk
	Recursive bool // allow directory arguments
}

// Rm implements `git rm [--cached] [-r] <path>...` — removes paths
// from the index and (unless Cached) the working tree.
func Rm(opts RmOptions) (*Result, error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if len(opts.Paths) == 0 {
		return nil, errors.New("rm: at least one path required")
	}
	r, err := openLinked(opts.RepoPath, false)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, fmt.Errorf("worktree: %w", err)
	}
	removed := 0
	err = withLockedIndexBatch(r, w, func() error {
		idx, err := r.Storer.Index()
		if err != nil {
			return fmt.Errorf("index: %w", err)
		}
		root := w.Filesystem.Root()

		// Expand each argument to the tracked files it covers, mirroring
		// git's pathspec rules: a file matches itself; a directory needs -r
		// and matches every tracked file under it.
		var files []string
		for _, p := range opts.Paths {
			p = filepath.ToSlash(filepath.Clean(p))
			var matched []string
			isDir := false
			for _, e := range idx.Entries {
				if e.Name == p {
					matched = append(matched, e.Name)
				} else if strings.HasPrefix(e.Name, p+"/") {
					isDir = true
					matched = append(matched, e.Name)
				}
			}
			if len(matched) == 0 {
				return fmt.Errorf("rm: pathspec %q did not match any tracked files", p)
			}
			if isDir && !opts.Recursive {
				return fmt.Errorf("rm: not removing %q recursively without -r", p)
			}
			files = append(files, matched...)
		}

		if opts.Cached {
			for _, name := range files {
				if _, err := idx.Remove(name); err != nil {
					return err
				}
			}
			idx.Cache = nil
			if err := r.Storer.SetIndex(idx); err != nil {
				return err
			}
		} else {
			for _, name := range files {
				if nestedWorktreePath(root, name) {
					return fmt.Errorf("path %q belongs to a nested repository", name)
				}
				full := filepath.Join(root, name)
				if fi, err := os.Lstat(full); err == nil && fi.IsDir() {
					if err := guardNestedRepositories(full, "rm"); err != nil {
						return err
					}
				}
			}
			for _, name := range files {
				if _, err := w.Remove(name); err != nil {
					return fmt.Errorf("rm %s: %w", name, err)
				}
			}
		}
		removed = len(files)
		return nil
	})
	if err != nil {
		return nil, err
	}
	suffix := ""
	if opts.Cached {
		suffix = " (index only)"
	}
	return &Result{Success: true, Message: fmt.Sprintf("Removed %d file(s)%s", removed, suffix)}, nil
}
