package git

import (
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"os"
	"path/filepath"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

func renameBranch(repo *gogit.Repository, dir string, args []string) (*ExecResult, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, ErrUnsupported
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return nil, err
	}
	var old plumbing.ReferenceName
	next := plumbing.NewBranchReferenceName(args[len(args)-1])
	if len(args) == 2 {
		old = plumbing.NewBranchReferenceName(args[0])
	} else if head.Type() == plumbing.SymbolicReference && head.Target().IsBranch() {
		old = head.Target()
	} else {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: cannot rename the current branch while not on any.\n"}, nil
	}
	if old.Validate() != nil || next.Validate() != nil {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: invalid branch name\n"}, nil
	}
	ref, err := repo.Reference(old, false)
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: no branch named '%s'\n", old.Short())}, nil
	}
	if err != nil || ref.Type() != plumbing.HashReference {
		return nil, ErrUnsupported
	}
	if old == next {
		return &ExecResult{}, nil
	}
	if _, err := repo.Reference(next, false); err == nil {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: a branch named '%s' already exists\n", next.Short())}, nil
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, err
	}
	if _, err := repo.CommitObject(ref.Hash()); err != nil {
		return nil, err
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	if cfg.Branches[old.Short()] != nil || cfg.Branches[next.Short()] != nil {
		return nil, ErrUnsupported // moving branch config without dropping raw options
	}
	root, common, err := mainGitDir(dir)
	if err != nil {
		return nil, err
	}
	current := head.Type() == plumbing.SymbolicReference && head.Target() == old
	trees, err := collectWorktrees(dir)
	if err != nil {
		return nil, err
	}
	for _, tree := range trees {
		if tree.branch == old.Short() && (!current || evalSymlinksPartial(tree.path) != evalSymlinksPartial(root)) {
			return nil, ErrUnsupported // updating multiple worktree HEADs
		}
	}
	if _, err := os.Lstat(filepath.Join(common, "packed-refs")); !os.IsNotExist(err) {
		return nil, ErrUnsupported // the old name may also exist in packed refs
	}
	oldFile, newFile := filepath.Join(common, old.String()), filepath.Join(common, next.String())
	oldLog, newLog := filepath.Join(common, "logs", old.String()), filepath.Join(common, "logs", next.String())
	for _, name := range []string{oldFile, newFile, oldLog, newLog} {
		rel, err := filepath.Rel(common, name)
		if err != nil || symlinkedParent(common, filepath.ToSlash(rel)) != "" {
			return nil, ErrUnsupported
		}
	}
	if fi, err := os.Lstat(oldFile); err != nil || !fi.Mode().IsRegular() {
		return nil, ErrUnsupported
	}
	fi, err := os.Lstat(oldLog)
	hasLog := err == nil
	if hasLog && !fi.Mode().IsRegular() || !hasLog && !os.IsNotExist(err) {
		return nil, ErrUnsupported
	}
	if _, err := os.Lstat(newLog); !os.IsNotExist(err) {
		return nil, ErrUnsupported
	}
	for _, name := range []string{oldFile, newFile} {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return nil, err
		}
		lock, releaseFile, err := filesystem.CreateOwnedFile(name+".lock", 0o666)
		if err != nil {
			return nil, err
		}
		defer releaseFile()

		defer lock.Close()
	}
	if latest, err := repo.Reference(old, false); err != nil || latest.Hash() != ref.Hash() {
		return nil, fmt.Errorf("branch %q changed while locking", old.Short())
	}
	if _, err := os.Lstat(newFile); !os.IsNotExist(err) {
		return nil, fmt.Errorf("destination branch %q already exists", next.Short())
	}
	if hasLog {
		if err := os.MkdirAll(filepath.Dir(newLog), 0o755); err != nil {
			return nil, err
		}
		if err := os.Rename(oldLog, newLog); err != nil {
			return nil, err
		}
	}
	if err := os.Rename(oldFile, newFile); err != nil {
		if hasLog {
			_ = os.Rename(newLog, oldLog)
		}
		return nil, err
	}
	if current {
		if err := repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, next)); err != nil {
			_ = os.Rename(newFile, oldFile)
			if hasLog {
				_ = os.Rename(newLog, oldLog)
			}
			return nil, err
		}
	}
	return &ExecResult{}, nil
}
