package filesystem

import (
	"fmt"
	"github.com/go-git/go-billy/v5"
	"os"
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
	release, err := registerIndexLock(func() (func(), error) {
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
