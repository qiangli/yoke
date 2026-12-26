//go:build windows

package binmgr

import "os/exec"

func configureCancel(_ *exec.Cmd) {}
