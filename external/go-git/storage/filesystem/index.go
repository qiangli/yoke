package filesystem

import (
	"bufio"

	"github.com/go-git/go-billy/v5/osfs"
	"io"
	"os"
	"path/filepath"

	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/filesystem/dotgit"
	"github.com/go-git/go-git/v5/utils/ioutil"
)

type IndexStorage struct {
	alternatePath string
	commandLock   bool
	lock          *lockFile
	pending       bool
	writeErr      error
	dir           *dotgit.DotGit
}

func (s *IndexStorage) SetIndex(idx *index.Index) (err error) {
	if !s.commandLock {
		write := IndexStorage{dir: s.dir, alternatePath: s.alternatePath}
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

	fs, name := s.indexLocation()
	var f billy.File
	if s.pending {
		if err := s.lock.check(); err != nil {
			return nil, err
		}
		name += ".lock"
		f, err = fs.Open(name)
	} else {
		f, err = fs.Open(name)
	}
	if err != nil {
		if os.IsNotExist(err) {
			return idx, nil
		}

		return nil, err
	}

	defer ioutil.CheckClose(f, &err)

	var fi os.FileInfo
	var statErr error
	if file, ok := f.(interface{ Stat() (os.FileInfo, error) }); ok {
		fi, statErr = file.Stat()
	} else {
		fi, statErr = fs.Stat(name)
	}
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
	fs, name := s.indexLocation()
	if s.alternatePath != "" {
		parent := filepath.Dir(s.alternatePath)
		info, err := os.Stat(parent)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, &os.PathError{Op: "open index directory", Path: parent, Err: os.ErrInvalid}
		}
	}
	lock, err := acquireLock(fs, name)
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

// SetIndexPath selects an alternate index for this repository handle.
func (s *IndexStorage) SetIndexPath(path string) { s.alternatePath = path }
func (s *IndexStorage) IndexPath() string {
	fs, name := s.indexLocation()
	return filepath.Join(fs.Root(), name)
}
func (s *IndexStorage) indexLocation() (billy.Filesystem, string) {
	if s.alternatePath != "" {
		return osfs.New(filepath.Dir(s.alternatePath)), filepath.Base(s.alternatePath)
	}
	return s.dir.Fs(), "index"
}
