package filesystem

import (
	"fmt"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"os"
)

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
