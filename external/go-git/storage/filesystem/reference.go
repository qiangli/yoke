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
	f, err := s.fs.OpenFile(name+".lock", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0666)
	if err != nil {
		return nil, err
	}
	_, err = fmt.Fprintln(f, hash)
	cerr := f.Close()
	if err == nil {
		err = cerr
	}
	if err != nil {
		_ = s.fs.Remove(name + ".lock")
		return nil, err
	}
	s.origHeadPending = true
	return s.finishOrigHead, nil
}

func (s *Storage) finishOrigHead(publish bool) error {
	if !s.origHeadPending {
		return nil
	}
	var err error
	if publish {
		err = s.fs.Rename("ORIG_HEAD.lock", "ORIG_HEAD")
	} else {
		err = s.fs.Remove("ORIG_HEAD.lock")
	}
	if err == nil {
		s.origHeadPending = false
	}
	return err
}
