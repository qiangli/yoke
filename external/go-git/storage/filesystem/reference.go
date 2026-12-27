// Modified for yoke; the changes are described in README.yoke.md.

package filesystem

import (
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem/internal/lockcleanup"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"os"
)

// TemporaryDirectory removes the owned staging directory on release or interruption.
func TemporaryDirectory(parent, prefix string) (path string, release func(), err error) {
	release, err = lockcleanup.Register(func() (func(), error) {
		tmp, e := os.MkdirTemp(parent, prefix)
		if e != nil {
			return nil, e
		}
		path = tmp
		return func() { os.RemoveAll(tmp) }, nil
	})
	return
}

type ReferenceStorage struct {
	dir *dotgit.DotGit
}

func (r *ReferenceStorage) SetReference(ref *plumbing.Reference) error {
	return r.dir.SetRef(ref, nil)
}

func (r *ReferenceStorage) CheckAndSetReference(ref, old *plumbing.Reference) error {
	return r.dir.SetRef(ref, old)
}

func (r *ReferenceStorage) Reference(n plumbing.ReferenceName) (*plumbing.Reference, error) {
	return r.dir.Ref(n)
}

func (r *ReferenceStorage) IterReferences() (storer.ReferenceIter, error) {
	refs, err := r.dir.Refs()
	if err != nil {
		return nil, err
	}

	return storer.NewReferenceSliceIter(refs), nil
}

func (r *ReferenceStorage) RemoveReference(n plumbing.ReferenceName) error {
	return r.dir.RemoveRef(n)
}

func (r *ReferenceStorage) CountLooseRefs() (int, error) {
	return r.dir.CountLooseRefs()
}

func (r *ReferenceStorage) PackRefs() error {
	return r.dir.PackRefs()
}

// PrepareOrigHead stages ORIG_HEAD for publication immediately before a tip update.
// Calling finish(true) also handles operations that record ORIG_HEAD without
// changing the tip. finish(false) discards any outstanding lock.
func (s *Storage) PrepareOrigHead(hash plumbing.Hash) (finish func(bool) error, err error) {
	const name = "ORIG_HEAD"
	if info, err := s.fs.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cannot replace non-regular ORIG_HEAD")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	lock, err := acquireLock(s.fs, name)
	if err != nil {
		return nil, err
	}
	if _, err = fmt.Fprintln(lock.file, hash); err != nil {
		lock.release()
		return nil, err
	}
	s.origHead = lock
	return func(publish bool) error {
		if s.origHead != lock {
			return nil
		}
		return s.finishOrigHead(publish)
	}, nil
}
func (s *Storage) finishOrigHead(publish bool) error {
	lock := s.origHead
	if lock == nil {
		return nil
	}
	s.origHead = nil
	defer lock.release()
	if publish {
		return lock.publish()
	}
	return nil
}

// LockReference reserves a tip before changing its worktree or index. A zero
// expected hash requires an unborn tip. SetReference publishes the new value.
func (s *Storage) LockReference(name plumbing.ReferenceName, expected plumbing.Hash) (func(), error) {
	if s.ExpectedTip != nil && (s.ExpectedTip.Name() != name || s.ExpectedTip.Hash() != expected) {
		return nil, fmt.Errorf("reference %s changed concurrently", name)
	}
	if s.refLock != nil {
		return nil, fmt.Errorf("reference transaction already active")
	}
	lock, err := s.referenceLock(name)
	if err != nil {
		return nil, err
	}
	prior, err := s.Reference(name)
	if err != nil && !errors.Is(err, plumbing.ErrReferenceNotFound) {
		lock.release()
		return nil, err
	}
	if prior == nil && !expected.IsZero() || prior != nil && (prior.Type() != plumbing.HashReference || prior.Hash() != expected) {
		lock.release()
		return nil, fmt.Errorf("reference %s changed concurrently", name)
	}
	var headLock *lockFile
	if s.ExpectedTip != nil && name != plumbing.HEAD {
		headLock, err = s.referenceLock(plumbing.HEAD)
		if err != nil {
			lock.release()
			return nil, err
		}
		head, e := s.Reference(plumbing.HEAD)
		if e != nil || head.Type() != plumbing.SymbolicReference || head.Target() != name {
			headLock.release()
			lock.release()
			return nil, fmt.Errorf("HEAD changed during reference update")
		}
	}
	s.refLock = lock
	return func() {
		s.refLock = nil
		lock.release()
		if headLock != nil {
			headLock.release()
		}
	}, nil
}

func (s *Storage) referenceLock(name plumbing.ReferenceName) (*lockFile, error) {
	if err := dotgit.ValidateReferenceName(name); err != nil {
		return nil, err
	}
	if info, err := s.fs.Lstat(name.String()); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("cannot replace non-regular reference %s", name)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return acquireLock(s.fs, name.String())
}

func (s *Storage) CheckAndSetReference(ref, old *plumbing.Reference) error {
	lock := s.refLock
	if lock != nil && lock.target != ref.Name().String() {
		return fmt.Errorf("reference destination changed during update")
	}
	if lock == nil {
		var err error
		lock, err = s.referenceLock(ref.Name())
		if err != nil {
			return err
		}
		defer lock.release()
	}
	if expected := s.ExpectedTip; expected != nil && expected.Name() == ref.Name() {
		prior, e := s.Reference(ref.Name())
		if e != nil && !errors.Is(e, plumbing.ErrReferenceNotFound) {
			return e
		}
		if prior == nil && !expected.Hash().IsZero() || prior != nil && (prior.Type() != plumbing.HashReference || prior.Hash() != expected.Hash()) {
			return fmt.Errorf("reference %s changed concurrently", ref.Name())
		}
	}
	if old != nil {
		prior, err := s.Reference(ref.Name())
		if err != nil {
			return err
		}
		if prior.String() != old.String() {
			return fmt.Errorf("reference %s changed concurrently", ref.Name())
		}
	}
	value := ref.Hash().String()
	if ref.Type() == plumbing.SymbolicReference {
		value = "ref: " + ref.Target().String()
	}
	if _, err := fmt.Fprintln(lock.file, value); err != nil {
		return err
	}
	if s.BeforeTipUpdate != nil {
		if err := s.BeforeTipUpdate(ref); err != nil {
			return err
		}
	}
	if ref.Name() == plumbing.HEAD || ref.Name().IsBranch() {
		if err := s.finishOrigHead(true); err != nil {
			return err
		}
		if err := s.PublishIndex(); err != nil {
			return err
		}
	}
	return lock.publish()
}

// LockCommitReference also accepts the transaction this worktree operation
// reserved before applying a merge or replay to its files.
func (s *Storage) LockCommitReference(name plumbing.ReferenceName, expected plumbing.Hash) (func(), error) {
	if s.refLock != nil && s.ExpectedTip != nil && s.refLock.target == name.String() && s.ExpectedTip.Name() == name && s.ExpectedTip.Hash() == expected {
		return func() {}, nil
	}
	return s.LockReference(name, expected)
}
