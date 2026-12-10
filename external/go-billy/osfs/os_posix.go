//go:build !plan9 && !windows && !wasm && !aix
// +build !plan9,!windows,!wasm,!aix

// Yoke modification (S832): the build constraint above also excludes aix.
// aix is a unix with no flock(2) — golang.org/x/sys/unix does not define
// unix.Flock there — so upstream's "everything that is not plan9, windows or
// wasm" constraint did not select a working file for aix, it selected one
// that cannot compile. os_aix.go carries the aix variant. No other change.
// See external/go-billy/README.yoke.md.

package osfs

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func (f *file) Lock() error {
	f.m.Lock()
	defer f.m.Unlock()

	return unix.Flock(int(f.File.Fd()), unix.LOCK_EX)
}

func (f *file) Unlock() error {
	f.m.Lock()
	defer f.m.Unlock()

	return unix.Flock(int(f.File.Fd()), unix.LOCK_UN)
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
