//go:build darwin

package bus

import (
	"bytes"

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

func init() { processInvokedName = darwinInvokedName }

// darwinInvokedName reads argv[0] from kern.procargs2: an int32 argument
// count, the executable path, NUL padding, then the arguments.
func darwinInvokedName(pid int) (string, bool) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 5 {
		return "", false
	}
	rest := raw[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return "", false
	}
	rest = bytes.TrimLeft(rest[end:], "\x00")
	if end = bytes.IndexByte(rest, 0); end >= 0 {
		rest = rest[:end]
	}
	return string(rest), len(rest) > 0
}

func harnessAttended(pid int) bool {
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err == nil && p != nil && int(p.Eproc.Ucred.Uid) == unix.Getuid() && p.Eproc.Tdev != -1 && p.Eproc.Tpgid > 0 && p.Eproc.Tpgid == p.Eproc.Pgid
}
