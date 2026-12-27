package filesystem

import (
	"bufio"
	"os"
	"sync/atomic"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"github.com/go-git/go-git/v5/utils/ioutil"
)

type IndexStorage struct {
	commandLock bool
	published   *atomic.Bool
	pending     bool
	writeErr    error
	dir         *dotgit.DotGit
}

func (s *IndexStorage) SetIndex(idx *index.Index) (err error) {
	if !s.commandLock {
		write := IndexStorage{dir: s.dir}
		release, err := write.BeginIndexLock()
		if err != nil {
			return err
		}
		defer release()
		if err := write.SetIndex(idx); err != nil {
			return err
		}
		return write.PublishIndex()
	}
	defer func() { s.writeErr = err }()
	f, err := s.dir.Fs().OpenFile("index.lock", os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	err = index.NewEncoder(bw).Encode(idx)
	if err == nil {
		err = bw.Flush()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	s.pending = err == nil
	return err
}

func (s *IndexStorage) Index() (i *index.Index, err error) {
	idx := &index.Index{
		Version: 2,
	}

	var f billy.File
	if s.pending {
		f, err = s.dir.Fs().Open("index.lock")
	} else {
		f, err = s.dir.Index()
	}
	if err != nil {
		if os.IsNotExist(err) {
			return idx, nil
		}

		return nil, err
	}

	defer ioutil.CheckClose(f, &err)

	fi, statErr := s.dir.Fs().Stat(f.Name())
	if statErr == nil {
		idx.ModTime = fi.ModTime()
	}

	d := index.NewDecoder(f)
	err = d.Decode(idx)
	return idx, err
}

// BeginIndexLock acquires the on-disk lock for this command. Release discards
// uncommitted data and unregisters the process signal handler.
func (s *IndexStorage) BeginIndexLock() (func(), error) {
	fs := s.dir.Fs()
	published := new(atomic.Bool)
	release, err := registerIndexLock(func() (func(), error) {
		f, err := s.dir.IndexWriter()
		if err != nil {
			return nil, err
		}
		fi, err := fs.Lstat("index.lock")
		cerr := f.Close()
		if err == nil {
			err = cerr
		}
		if err != nil {
			_ = fs.Remove("index.lock")
			return nil, err
		}
		return func() {
			if published.Load() {
				return
			}
			current, err := fs.Lstat("index.lock")
			if err == nil && (fi.Sys() == nil || os.SameFile(fi, current)) {
				_ = fs.Remove("index.lock")
			}
		}, nil
	})
	if err != nil {
		return nil, err
	}
	s.commandLock, s.pending, s.writeErr, s.published = true, false, nil, published
	return func() { release(); s.commandLock, s.pending, s.writeErr, s.published = false, false, nil, nil }, nil
}

// IndexWriteError preserves the filesystem error through a porcelain refusal.
func (s *IndexStorage) IndexWriteError() error { return s.writeErr }

// PublishIndex atomically installs this command's staged index before its refs move.
func (s *IndexStorage) PublishIndex() error {
	if !s.pending {
		return nil
	}
	if err := s.dir.Fs().Rename("index.lock", "index"); err != nil {
		return err
	}
	s.published.Store(true)
	s.pending, s.commandLock = false, false
	return nil
}
