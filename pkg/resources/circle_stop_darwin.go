package resources

import (
	"errors"
	"syscall"
)

// StartBackground makes the wrapper the session and process group leader.
// Stopping only the wrapper leaves the vendor running.
func stopCircleGroup(pid int) error {
	if pid <= 1 {
		return errors.New("invalid circle process group")
	}
	return syscall.Kill(-pid, syscall.SIGKILL)
}
