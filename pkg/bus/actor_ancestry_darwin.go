//go:build darwin

package bus

import (
	"bytes"
	"encoding/binary"

	"golang.org/x/sys/unix"
)

func parentProcessID(pid int) (int, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || proc == nil {
		return 0, false
	}
	return int(proc.Eproc.Ppid), true
}

func processName(pid int) (string, bool) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || proc == nil {
		return "", false
	}
	comm := proc.Proc.P_comm[:]
	if i := bytes.IndexByte(comm, 0); i >= 0 {
		comm = comm[:i]
	}
	return string(comm), len(comm) > 0
}

func init() { processInvokedName = darwinInvokedName; processCommand = darwinCommand }

// darwinInvokedName reads argv[0] from kern.procargs2: an int32 argument
// count, the executable path, NUL padding, then the arguments.
func darwinInvokedName(pid int) (string, bool) {
	_, args := darwinCommand(pid)
	if len(args) == 0 {
		return "", false
	}
	return args[0], args[0] != ""
}

// kern.procargs2 includes the environment after argc arguments. Never
// interpret those bytes as command arguments.
func darwinCommand(pid int) (string, []string) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 5 {
		return "", nil
	}
	count := int(binary.NativeEndian.Uint32(raw[:4]))
	path, rest, ok := bytes.Cut(raw[4:], []byte{0})
	if !ok {
		return "", nil
	}
	return string(path), commandPrefix(bytes.TrimLeft(rest, "\x00"), count)
}

func harnessAttended(pid int) bool {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && p != nil && int(p.Eproc.Ucred.Uid) == unix.Getuid() && p.Eproc.Tdev != -1 && p.Eproc.Tpgid > 0 && p.Eproc.Tpgid == p.Eproc.Pgid
}
