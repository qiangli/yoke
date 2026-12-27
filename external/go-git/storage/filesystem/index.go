package filesystem

import (
	"bufio"

	"io"
	"os"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"github.com/go-git/go-git/v5/utils/ioutil"
)

type IndexStorage struct {
	commandLock bool
	lock        *lockFile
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
	f := s.lock.file
	if err = s.lock.check(); err != nil {
		return err
	}
	if err = f.Truncate(0); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	err = index.NewEncoder(bw).Encode(idx)
	if err == nil {
		err = bw.Flush()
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
		if err := s.lock.check(); err != nil {
			return nil, err
		}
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
	lock, err := acquireLock(s.dir.Fs(), "index")
	if err != nil {
		return nil, err
	}
	s.lock, s.commandLock, s.pending, s.writeErr = lock, true, false, nil
	return func() {
		lock.release()
		if s.lock == lock {
			s.lock, s.commandLock, s.pending, s.writeErr = nil, false, false, nil
		}
	}, nil
}

// IndexWriteError preserves the filesystem error through a porcelain refusal.
func (s *IndexStorage) IndexWriteError() error { return s.writeErr }

// PublishIndex atomically installs this command's staged index before its refs move.
func (s *IndexStorage) PublishIndex() error {
	if !s.pending {
		return nil
	}
	if err := s.lock.publish(); err != nil {
		return err
	}
	s.pending, s.commandLock = false, false
	return nil
}
