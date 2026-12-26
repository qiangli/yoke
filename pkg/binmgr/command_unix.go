//go:build !windows

package binmgr

import (
	"os/exec"
	"syscall"
	"time"
)

const commandWaitDelay = 30 * time.Second

func configureCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = commandWaitDelay
}
