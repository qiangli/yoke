//go:build !windows

package room

import (
	"errors"
	"os"
	"syscall"
)

// PidAlive reports whether pid names a process that is still RUNNING.
//
// Signal 0 asks only whether a pid EXISTS, and on Unix a process that has
// exited but not been reaped — a zombie — still answers it. That distinction
// was the `room "NAME" is already live (pid N)` loop: an inbox watcher died,
// its unreaped corpse kept answering the probe, and every new watch was
// refused by a holder that could never run again. Existence is therefore
// necessary but not sufficient: where the OS states whether the process has
// exited (processZombie), an exited holder is dead no matter what signal 0
// reports. Windows answers the same question its own way (GetExitCodeProcess,
// see pidalive_windows.go); a Unix that offers no state keeps the signal-0
// answer rather than guessing.
func PidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if !signalZeroOK(pid) {
		return false
	}
	return !processZombie(pid)
}

// signalZeroOK is the classic existence probe: deliver nothing, ask only
// whether the kernel knows the pid.
func signalZeroOK(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// pidNotPermitted reports that the kernel knows pid as a running process but
// refuses this one the signal. An agent's sandbox answers so for every process outside it, and
// so does a stranger's process that took over a dead holder's pid. It is
// therefore no proof of life by itself; a caller also needs the birth time.
// Where the system tells neither owner nor birth time, nothing could ever be
// proven or disproven, so there it is never reported.
func pidNotPermitted(pid int) bool {
	if !processFacts {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return errors.Is(p.Signal(syscall.Signal(0)), syscall.EPERM) && !processZombie(pid)
}
