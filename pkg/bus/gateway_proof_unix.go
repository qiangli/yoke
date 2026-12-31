//go:build linux || darwin

package bus

import (
	"os"

	"golang.org/x/sys/unix"
)

func newRecordSocketPair() (parent, child *os.File, err error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	unix.CloseOnExec(fds[0])
	unix.CloseOnExec(fds[1])
	return os.NewFile(uintptr(fds[0]), "gateway record server"), os.NewFile(uintptr(fds[1]), "gateway record"), nil
}

// parentMadeSocket: f is a Unix socket whose peer, as the kernel recorded it
// when the pair was made, is this process's parent.
func parentMadeSocket(f *os.File) bool {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return false
	}
	pid, ok := socketPeerPID(int(f.Fd()))
	return ok && pid > 1 && pid == os.Getppid()
}
