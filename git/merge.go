package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// isAncestor reports whether commit a is an ancestor of (or equal to)
// commit b. On shallow clones the history walk can hit the depth
// boundary; a missing object is treated as "cannot prove ancestry"
// (false) rather than an error, so callers degrade to the divergence
// message instead of failing outright.
func isAncestor(r *gogit.Repository, a, b plumbing.Hash) (bool, error) {
	if a == b {
		return true, nil
	}
	ca, err := r.CommitObject(a)
	if err != nil {
		return false, fmt.Errorf("commit %s: %w", a, err)
	}
	cb, err := r.CommitObject(b)
	if err != nil {
		return false, fmt.Errorf("commit %s: %w", b, err)
	}
	ok, err := ca.IsAncestor(cb)
	if err != nil {
		if errors.Is(err, plumbing.ErrObjectNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("ancestry walk: %w", err)
	}
	return ok, nil
}

// treeChanges returns the tree-level changes from commit a to commit b.
func treeChanges(r *gogit.Repository, a, b plumbing.Hash) (object.Changes, error) {
	ca, err := r.CommitObject(a)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w", a, err)
	}
	cb, err := r.CommitObject(b)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w", b, err)
	}
	ta, err := ca.Tree()
	if err != nil {
		return nil, fmt.Errorf("tree %s: %w", a, err)
	}
	tb, err := cb.Tree()
	if err != nil {
		return nil, fmt.Errorf("tree %s: %w", b, err)
	}
	return object.DiffTree(ta, tb)
}

// ffUpdate fast-forwards the checked-out branch from oldHash to target:
// branch ref, index, and working tree all end up at target. Local
// uncommitted changes survive as long as they don't touch a path the
// fast-forward changes — the same rule real `git merge --ff-only`
// applies. A conflicting local change aborts with a git-style error
// before anything is mutated.
func ffUpdate(r *gogit.Repository, w *gogit.Worktree, branch plumbing.ReferenceName, oldHash, target plumbing.Hash) (retErr error) {
	if branch != "" {
		if storage, ok := r.Storer.(interface {
			LockReference(plumbing.ReferenceName, plumbing.Hash) (func(), error)
		}); ok {
			release, err := storage.LockReference(branch, oldHash)
			if err != nil {
				return err
			}
			defer release()
		}
	}
	paths, err := safePathsBetween(r, w.Filesystem.Root(), oldHash, target)
	if err != nil {
		return err
	}
	return applyFastForwardPaths(r, w, branch, target, paths)
}

func applyFastForwardPaths(r *gogit.Repository, w *gogit.Worktree, branch plumbing.ReferenceName, target plumbing.Hash, paths []checkoutPath) (retErr error) {
	st, err := worktreeStatus(w)
	if err != nil {
		return err
	}
	root := w.Filesystem.Root()
	if err := refuseSymlinkedParents(root, paths); err != nil {
		return err
	}
	idx, err := r.Storer.Index()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	entries, removed := map[string]*index.Entry{}, map[string]bool{}
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			return fmt.Errorf("%w: unmerged index entry %s", errMergeOverwrite, e.Name)
		}
		entries[e.Name] = e
	}
	var pending []checkoutPath
	for _, p := range paths {
		e := entries[p.name]
		status := st[p.name]
		if entryIs(e, p.to) {
			if e == nil && status != nil && status.Worktree == gogit.Untracked {
				return fmt.Errorf("%w: %s", errMergeOverwrite, p.name)
			}
			continue
		}
		dirty := status != nil && status.Worktree != gogit.Unmodified && status.Worktree != gogit.Deleted
		if !entryIs(e, p.from) || e != nil && e.Mode != filemode.Submodule && dirty {
			return fmt.Errorf("%w: %s", errMergeOverwrite, p.name)
		}
		pending = append(pending, p)
		if p.to == nil {
			removed[p.name] = true
		}
	}
	pending, err = preserveMissingDescendants(root, pending, entries, st, removed)
	if err != nil {
		return err
	}
	blocked := &checkoutConflict{}
	written := []string{}
	for _, p := range pending {
		if p.to != nil {
			if p.to.Mode != filemode.Submodule {
				if err := objectPresent(r, p.to.Hash); err != nil {
					return fmt.Errorf("object %s for %s: %w", p.to.Hash, p.name, err)
				}
			}
			written = append(written, p.name)
		}
		if err := checkoutObstacles(root, p, entries, st, removed, blocked); err != nil {
			return err
		}
	}
	if err := mergeObstructionError(w, blocked); err != nil {
		return err
	}
	var affected []string
	defer func() {
		if retErr != nil && len(affected) > 0 {
			retErr = fmt.Errorf("%w (worktree paths possibly changed: %s)", retErr, strings.Join(affected, ", "))
		}
	}()
	// Removals first: a removed path may make room for a written one.
	for _, p := range pending {
		if p.to != nil {
			continue
		}
		affected = append(affected, p.name)
		if err := removeTracked(root, p.name); err != nil {
			return err
		}
		if _, err := idx.Remove(p.name); err != nil && !errors.Is(err, index.ErrEntryNotFound) {
			return fmt.Errorf("index remove %s: %w", p.name, err)
		}
	}
	for _, p := range pending {
		if p.to == nil {
			continue
		}
		affected = append(affected, p.name)
		if p.to.Mode == filemode.Submodule {
			// A moved pin changes the gitlink in the index and nothing
			// else, as git does: the submodule's own checkout stays where
			// it is until `submodule update`. This path used to refuse,
			// so one unrelated untracked file in the superproject blocked
			// every pull that moved a pin (umbrella todo b0f81504).
			if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(p.name)), 0o755); err != nil {
				return fmt.Errorf("mkdir for submodule %s: %w", p.name, err)
			}
			entry, err := idx.Entry(p.name)
			if err != nil {
				entry = idx.Add(p.name)
			}
			entry.Hash = p.to.Hash
			entry.Mode = filemode.Submodule
			entry.Size = 0
			continue
		}
		_, err := writeBlobToWorktree(r, root, p.name, *p.to)
		if err != nil {
			return err
		}
		entry, err := idx.Entry(p.name)
		if err != nil {
			entry = idx.Add(p.name)
		}
		entry.Hash = p.to.Hash
		entry.Mode = p.to.Mode
	}
	if err := finishMergeIndex(r, root, idx, written); err != nil {
		return err
	}
	if err := r.Storer.SetIndex(idx); err != nil {
		return fmt.Errorf("write index: %w", err)
	}
	if branch == "" {
		return nil
	}
	if err := r.Storer.SetReference(plumbing.NewHashReference(branch, target)); err != nil {
		return fmt.Errorf("update %s: %w", branch, err)
	}
	return nil
}

// writeBlobToWorktree materializes one tree entry under root and
// returns the blob size.
func writeBlobToWorktree(r *gogit.Repository, root, name string, te object.TreeEntry) (int64, error) {
	blob, err := r.BlobObject(te.Hash)
	if err != nil {
		return 0, fmt.Errorf("blob %s (%s): %w", te.Hash, name, err)
	}
	rd, err := blob.Reader()
	if err != nil {
		return 0, fmt.Errorf("read blob %s: %w", name, err)
	}
	defer rd.Close()
	full, err := prepareWrite(root, name)
	if err != nil {
		return 0, err
	}

	symlinks, _ := configValue(r, "core", "symlinks")
	if te.Mode == filemode.Symlink && disabledStatusBool(strings.ToLower(symlinks)) {
		te.Mode = filemode.Regular
	}
	if te.Mode == filemode.Symlink {
		data, err := io.ReadAll(rd)
		if err != nil {
			return 0, fmt.Errorf("read symlink blob %s: %w", name, err)
		}
		if err := os.Symlink(string(data), full); err != nil {
			return 0, fmt.Errorf("symlink %s: %w", name, err)
		}
		return blob.Size, nil
	}

	mode, err := te.Mode.ToOSFileMode()
	if err != nil {
		mode = 0o644
	}
	f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm()|0222)
	if err != nil {
		return 0, fmt.Errorf("write %s: %w", name, err)
	}
	if _, err := io.Copy(f, rd); err != nil {
		f.Close()
		return 0, fmt.Errorf("write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return 0, fmt.Errorf("close %s: %w", name, err)
	}
	return blob.Size, nil
}

// removeEmptyParents deletes now-empty parent directories of name,
// stopping at root. Best-effort: a non-empty dir ends the walk.
func removeEmptyParents(root, name string) {
	dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(name)))
	for dir != root && strings.HasPrefix(dir, root) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

// MergeOptions configures a Merge call.
type MergeOptions struct {
	NoVerify, NoGPGSign bool
	RepoPath            string
	Ref                 string // branch, tag, or commit to merge into HEAD
	FFOnly              bool   // refuse a merge that needs a merge commit
	NoFF                bool   // record a merge commit even when fast-forward is possible
	Message             string // merge-commit message override (NoFF only)
	Context             context.Context
}

var errMergeOverwrite = errors.New("local changes would be overwritten by merge")

func mergeObstructionError(w *gogit.Worktree, blocked *checkoutConflict) error {
	for _, name := range blocked.untracked {
		ignored, err := ignoredAddPath(w, name, false)
		if err != nil {
			return err
		}
		if ignored {
			return fmt.Errorf("%w: replacing a directory containing ignored path %s", ErrUnsupported, name)
		}
	}
	if names := sortedUnique(append(blocked.local, blocked.untracked...)); len(names) != 0 {
		return fmt.Errorf("%w: %s", errMergeOverwrite, strings.Join(names, ", "))
	}
	return nil
}

// A merge commit records the entire index. Check staged changes against
// HEAD even when a staged deletion has an untracked replacement.
func checkMergeIndex(r *gogit.Repository) error {
	head, err := headEntries(r)
	if err != nil {
		return err
	}
	idx, err := r.Storer.Index()
	if err != nil {
		return err
	}
	for _, e := range idx.Entries {
		h, ok := head[e.Name]
		if !ok || e.Stage != 0 || !entryIs(e, &h) {
			return fmt.Errorf("%w: %s", errMergeOverwrite, e.Name)
		}
		delete(head, e.Name)
	}
	for name := range head {
		return fmt.Errorf("%w: %s", errMergeOverwrite, name)
	}
	return nil
}

var errMergeNotFF = errors.New("Not possible to fast-forward, aborting.")

var errMergeUnfinished = errors.New("You have not concluded your merge (MERGE_HEAD exists). Conclude it with git commit, or give it up with git reset --hard.")

// Merge integrates opts.Ref into the current branch. Fast-forward
// merges (the target is a descendant of HEAD) are fully supported,
// including --no-ff merge commits. Diverged histories perform a real
// 3-way merge via threeWayMerge; unreconcilable paths come back as a
// *ConflictError with the repository left untouched.
func Merge(opts MergeOptions) (outcome *Result, returnErr error) {
	if opts.RepoPath == "" {
		opts.RepoPath = "."
	}
	if opts.Ref == "" {
		return nil, errors.New("merge: a branch, tag, or commit to merge is required")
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
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil, &returnErr) }()
	return mergeLocked(r, w, opts, nil)
}

func mergeLocked(r *gogit.Repository, w *gogit.Worktree, opts MergeOptions, beforeCommit func(string) (string, error)) (result *Result, returnErr error) {
	ctx := opts.Context
	if ctx == nil {
		ctx = context.Background()
	}
	headRef, err := r.Head()
	if err != nil {
		return nil, fmt.Errorf("HEAD: %w", err)
	}
	if !headRef.Name().IsBranch() {
		return nil, errors.New("merge: not on a branch (detached HEAD)")
	}
	target, err := writeCommitTarget(r, opts.Ref)
	if err != nil {
		return nil, fmt.Errorf("merge: %q — not something we can merge: %w", opts.Ref, err)
	}

	if mergeInProgress(w.Filesystem.Root()) {
		return nil, fmt.Errorf("merge: %w", errMergeUnfinished)
	}

	headHash := headRef.Hash()
	if behind, err := isAncestor(r, target.Hash, headHash); err != nil {
		return nil, err
	} else if behind {
		return &Result{Success: true, Message: "Already up to date."}, nil
	}
	ff, err := isAncestor(r, headHash, target.Hash)
	if err != nil {
		return nil, err
	}
	hooks := []string{"post-merge"}
	sign := ""
	if !ff || opts.NoFF {
		hooks = append([]string{"pre-merge-commit", "prepare-commit-msg", "commit-msg"}, hooks...)
		if !opts.NoGPGSign {
			sign = "commit.gpgsign"
		}
	}
	warn, err := checkCommandConfig(ctx, opts.RepoPath, "merge", hooks, opts.NoVerify, sign)
	if err != nil {
		return nil, err
	}
	defer func() {
		if result != nil && returnErr == nil {
			result.Warnings += warn
		}
	}()
	if !ff || opts.NoFF {
		release, e := reserveCommandTip(r)
		if e != nil {
			return nil, e
		}
		defer func() {
			if release != nil {
				release()
			}
		}()
		if beforeCommit != nil {
			run := beforeCommit
			beforeCommit = func(msg string) (string, error) {
				release()
				release = nil
				msg, e := run(msg)
				if e == nil {
					release, e = reserveCommandTip(r)
				}
				return msg, e
			}
		}
	}
	if !ff {
		if opts.FFOnly {
			return nil, errMergeNotFF
		}
		// Diverged histories: a genuine 3-way merge. threeWayMerge is
		// all-or-nothing — it returns a *ConflictError without mutating
		// anything when paths can't be reconciled, so no separate
		// --abort step is needed. A real merge always records a merge
		// commit, so NoFF is implied here.
		author, committer, err := commitSignatures(ctx, r)
		if err != nil {
			return nil, err
		}
		msg := opts.Message
		if msg == "" {
			msg = fmt.Sprintf("Merge %s into %s", opts.Ref, headRef.Name().Short())
		}
		return threeWayMerge(r, w, headHash, target.Hash, msg, author, committer, beforeCommit)
	}

	if !opts.NoFF {
		if err := ffUpdate(r, w, headRef.Name(), headHash, target.Hash); err != nil {
			return nil, err
		}
		return &Result{
			Success: true,
			Message: fmt.Sprintf("Updating %s..%s\nFast-forward", shortHash(headHash), shortHash(target.Hash)),
		}, nil
	}

	// --no-ff: advance the tree to target, then record a merge commit
	// with both parents. Requires a clean index (the commit captures the
	// index verbatim) and a configured identity (checked up front so we
	// don't move the branch and then fail to commit).
	if err := checkMergeIndex(r); err != nil {
		return nil, err
	}
	author, committer, err := commitSignatures(ctx, r)
	if err != nil {
		return nil, err
	}
	if err := ffUpdate(r, w, "", headHash, target.Hash); err != nil {
		return nil, fmt.Errorf("merge --no-ff: %w", err)
	}
	msg := opts.Message
	if msg == "" {
		msg = fmt.Sprintf("Merge %s into %s", opts.Ref, headRef.Name().Short())
	}
	idx, err := r.Storer.Index()
	if err != nil {
		return nil, err
	}
	if beforeCommit != nil {
		msg, err = beforeCommit(msg)
		if err != nil {
			return nil, err
		}
	}
	commit, err := w.CommitIndex(msg, &gogit.CommitOptions{
		Author:            author,
		Committer:         committer,
		Parents:           []plumbing.Hash{headHash, target.Hash},
		AllowEmptyCommits: true,
	}, idx)
	if err != nil {
		return nil, fmt.Errorf("merge commit: %w", err)
	}
	return &Result{
		Success: true,
		Message: fmt.Sprintf("Merge made by fast-forward strategy with merge commit %s", shortHash(commit)),
	}, nil
}

// commitSignature resolves the committer identity from the environment and
// git config.
func commitSignature(r *gogit.Repository) (*object.Signature, error) {
	_, committer, err := commitSignatures(context.Background(), r)
	return committer, err
}

// commitSignatures resolves the author and the committer of a merge commit,
// or says how to configure them.
func commitSignatures(ctx context.Context, r *gogit.Repository) (author, committer *object.Signature, err error) {
	a, c, err := identities(ctx, r)
	if err != nil {
		return nil, nil, err
	}
	for _, sig := range []object.Signature{a, c} {
		if sig.Name == "" || sig.Email == "" {
			return nil, nil, fmt.Errorf("user identity not configured — run %q and %q first", CLIName+" config user.name <name>", CLIName+" config user.email <email>")
		}
	}
	return &a, &c, nil
}

func shortHash(h plumbing.Hash) string {
	s := h.String()
	if len(s) > 7 {
		return s[:7]
	}
	return s
}

// Record the final on-disk files after conversion. Never refresh unrelated
// entries, which may have unstaged changes.
func finishMergeIndex(r *gogit.Repository, root string, idx *index.Index, names []string) error {
	if _, err := newEOLFilter(r, root).convertEntries(idx, names); err != nil {
		return err
	}
	written := make(map[string]bool, len(names))
	for _, name := range names {
		written[name] = true
	}
	for _, entry := range idx.Entries {
		if written[entry.Name] && entry.Mode != filemode.Submodule {
			if err := refreshIndexStat(filepath.Join(root, filepath.FromSlash(entry.Name)), entry); err != nil {
				return err
			}
		}
	}
	return nil
}
