//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package agentpty

import (
	"os"

	"golang.org/x/sys/unix"
)

// ptyInRawMode reports whether f is a terminal whose canonical (line-editing)
// input flag is cleared. Uses SyscallConn().Control so f stays non-blocking.
func ptyInRawMode(f *os.File) bool {
	if f == nil {
		return false
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return false
	}
	raw := false
	_ = rc.Control(func(fd uintptr) {
		if st, gerr := unix.IoctlGetTermios(int(fd), unix.TIOCGETA); gerr == nil {
			raw = st.Lflag&unix.ICANON == 0
		}
	})
	return raw
}
