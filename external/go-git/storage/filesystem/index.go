// Modified for yoke; the changes are described in README.yoke.md.

package filesystem

import (
	"bufio"
	"fmt"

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
	checkOriginal bool
	original      os.FileInfo
	batch         *index.Index
	batchDirty    bool
	alternatePath string
	commandLock   bool
	lock          *lockFile
	pending       bool
	writeErr      error
	dir           *dotgit.DotGit
}

func (s *IndexStorage) SetIndex(idx *index.Index) (err error) {
	idx.ResolveInsertions()
	if s.batch != nil {
		s.batch, s.batchDirty = idx, true
		return nil
	}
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
	if s.batch != nil {
		return s.batch, nil
	}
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

// WithIndexBatch runs staging against a private index under the command lock.
func (s *IndexStorage) WithIndexBatch(stage func() error) error {
	if !s.commandLock || s.batch != nil {
		return os.ErrInvalid
	}
	if !s.checkOriginal {
		info, err := s.statIndex()
		if err != nil {
			return err
		}
		s.original, s.checkOriginal = info, true
	}
	idx, err := s.Index()
	if err != nil {
		return err
	}
	s.batch = idx
	defer func() { s.batch = nil; s.batchDirty = false }()
	if err := stage(); err != nil {
		return err
	}
	if !s.batchDirty {
		return nil
	}
	idx, s.batch = s.batch, nil
	return s.SetIndex(idx)
}

func (s *IndexStorage) statIndex() (os.FileInfo, error) {
	fs, name := s.indexLocation()
	info, err := fs.Lstat(name)
	if os.IsNotExist(err) {
		return nil, nil
	}
	return info, err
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
			s.original, s.checkOriginal = nil, false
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
	if s.checkOriginal {
		info, err := s.statIndex()
		if err != nil {
			return err
		}
		old := s.original
		if (info == nil) != (old == nil) || old != nil && (!info.ModTime().Equal(old.ModTime()) || old.Size() != info.Size() || old.Sys() != nil && !os.SameFile(info, old)) {
			return fmt.Errorf("index changed during staging")
		}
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

// BeforeIndexHook closes the descriptor so a Windows hook can replace
// index.lock. The lock path remains reserved until the commit finishes.
func (s *IndexStorage) BeforeIndexHook() error {
	l := s.lock
	if l == nil {
		return os.ErrInvalid
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished || !s.pending {
		return os.ErrInvalid
	}
	if err := l.check(); err != nil {
		return err
	}
	return l.close()
}

// RefreshHookIndex retains the index.lock that git add atomically replaces
// when an auto-staging commit passes it to a hook as GIT_INDEX_FILE.
func (s *IndexStorage) RefreshHookIndex() error {
	l := s.lock
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished || !s.pending {
		return os.ErrInvalid
	}
	name := l.target + ".lock"
	info, err := l.fs.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("hook index is not a regular file")
	}
	file, err := l.fs.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if f, ok := file.(interface{ Stat() (os.FileInfo, error) }); ok {
		st, e := f.Stat()
		if e != nil || !os.SameFile(info, st) {
			file.Close()
			return fmt.Errorf("hook index changed while reopening")
		}
	}
	if err := l.close(); err != nil {
		file.Close()
		return err
	}
	l.file, l.info, l.closed = file, info, false
	return nil
}
