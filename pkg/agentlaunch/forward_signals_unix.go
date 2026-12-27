//go:build !windows

package agentlaunch

import (
	"os"
	"syscall"
)

func forwardTermSignals() []os.Signal {
	return []os.Signal{os.Interrupt, syscall.SIGTERM}
}
