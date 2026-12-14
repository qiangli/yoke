package fleet

import "os/exec"

// StartBackground detaches a long-lived dispatcher child using the same
// platform-specific session and job handling as the supervisor.
func StartBackground(cmd *exec.Cmd) error {
	cmd.SysProcAttr = detachSysProcAttr()
	return startDetached(cmd)
}
