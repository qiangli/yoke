//go:build windows

package agentlaunch

import "os"

func forwardTermSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
