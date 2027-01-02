//go:build !windows

package gitstore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// pipeWait bounds the wait for output after git has ended or been killed.
const pipeWait = 2 * time.Second

// runOwned runs a git command that has a deadline in its own process group, so
// that a timeout or cancel also ends its credential helpers.
func runOwned(ctx context.Context, cmd *exec.Cmd) error {
	if _, bounded := ctx.Deadline(); !bounded {
		return cmd.Run()
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.Cancel = kill
	cmd.WaitDelay = pipeWait
	err := cmd.Run()
	// A helper that outlived a failed git is still in the group.
	if err != nil && cmd.Process != nil {
		_ = kill()
	}
	if errors.Is(err, exec.ErrWaitDelay) && ctx.Err() == nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}
