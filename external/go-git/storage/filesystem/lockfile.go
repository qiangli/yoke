// Modified for yoke; the changes are described in README.yoke.md.

package filesystem

import (
	"fmt"
	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/storage/filesystem/internal/lockcleanup"
	"os"
	"path/filepath"
	"sync"
)

// Keep the descriptor for the original inode until publication or discard.
// The mutex serializes publication with the process signal handler.
type lockFile struct {
	fs               billy.Filesystem
	target           string
	file             billy.File
	info             os.FileInfo
	mu               sync.Mutex
	closed, finished bool
	release          func()
}

func acquireLock(fs billy.Filesystem, target string) (*lockFile, error) {
	l := &lockFile{fs: fs, target: target}
	release, err := lockcleanup.Register(func() (func(), error) {
		var err error
		l.file, err = fs.OpenFile(target+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0666)
		if err != nil {
			return nil, err
		}
		if handle, ok := l.file.(interface{ Stat() (os.FileInfo, error) }); ok {
			l.info, err = handle.Stat()
		} else {
			l.info, err = fs.Lstat(target + ".lock")
		}
		if err != nil {
			_ = l.file.Close()
			return nil, err
		}
		return l.discard, nil
	})
	if err != nil {
		return nil, err
	}
	l.release = release
	return l, nil
}
func (l *lockFile) check() error {
	current, err := l.fs.Lstat(l.target + ".lock")
	if err != nil {
		return err
	}
	if l.info.Sys() != nil && !os.SameFile(l.info, current) {
		return fmt.Errorf("%s.lock was replaced", l.target)
	}
	return nil
}
func (l *lockFile) close() error {
	if l.closed {
		return nil
	}
	l.closed = true
	return l.file.Close()
}
func (l *lockFile) discard() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return
	}
	_ = l.close()
	if l.check() == nil {
		_ = l.fs.Remove(l.target + ".lock")
	}
	l.finished = true
}
func (l *lockFile) publish() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.finished {
		return fmt.Errorf("%s.lock already released", l.target)
	}
	if err := l.close(); err != nil {
		return err
	}
	if err := l.check(); err != nil {
		return err
	}
	if err := l.fs.Rename(l.target+".lock", l.target); err != nil {
		return err
	}
	l.finished = true
	return nil
}

// ReserveFile holds the adjacent lock until release or process interruption.
func ReserveFile(path string) (func(), error) {
	lock, err := acquireLock(osfs.New(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return nil, err
	}
	return lock.release, nil
}

// OwnTemporary registers creation and cleanup together so an interrupt cannot
// land between successful creation and registration.
func OwnTemporary(create func() (func(), error)) (func(), error) { return lockcleanup.Register(create) }

func CreateOwnedFile(path string, mode os.FileMode) (file *os.File, release func(), err error) {
	release, err = lockcleanup.Register(func() (func(), error) {
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if e != nil {
			return nil, e
		}
		info, e := f.Stat()
		if e != nil {
			f.Close()
			os.Remove(path)
			return nil, e
		}
		file = f
		return func() {
			f.Close()
			if current, e := os.Lstat(path); e == nil && os.SameFile(current, info) {
				os.Remove(path)
			}
		}, nil
	})
	return
}
