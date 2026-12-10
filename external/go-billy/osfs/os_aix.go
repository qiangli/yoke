//go:build aix
// +build aix

// Yoke addition (S832), not an upstream file. See
// external/go-billy/README.yoke.md.

package osfs

import (
	"errors"
	"os"
	"syscall"
)

// ErrLockUnsupported is returned by Lock on aix.
//
// aix has no flock(2), which is the only primitive os_posix.go locks with. A
// Lock that returned nil here would tell go-git that its read-modify-write of
// packed-refs or a ref file is serialized when it is not, and two writers would
// then silently lose one update. So the lock fails closed: the caller gets an
// error that names the cause and where the operation does work, and nothing is
// written under a lock that was never held.
var ErrLockUnsupported = errors.New(
	"go-billy osfs: file locking is unavailable on aix (the platform has no flock(2)), " +
		"so this write cannot be serialized against other writers — " +
		"run the git operation on linux, darwin, a BSD, solaris or windows")

func (f *file) Lock() error {
	f.m.Lock()
	defer f.m.Unlock()

	return ErrLockUnsupported
}

// Unlock is a no-op: Lock never succeeds on aix, so there is nothing to release.
func (f *file) Unlock() error {
	f.m.Lock()
	defer f.m.Unlock()

	return nil
}

func rename(from, to string) error {
	return os.Rename(from, to)
}

// umask sets umask to a new value, and returns a func which allows the
// caller to reset it back to what it was originally.
func umask(new int) func() {
	old := syscall.Umask(new)
	return func() {
		syscall.Umask(old)
	}
}
