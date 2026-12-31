//go:build !windows

package teamctl

import (
	"fmt"
	"syscall"
	"time"

	"github.com/qiangli/yoke/pkg/teamrun"
)

// killProcess asks first and forces after the grace time, and proves the
// process again before each signal.
func killProcess(a teamrun.Agent, grace time.Duration) error {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		if !sameProcess(a) {
			return nil
		}
		if err := syscall.Kill(a.PID, sig); err != nil && err != syscall.ESRCH {
			return err
		}
		for end := time.Now().Add(grace); sameProcess(a) && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if sameProcess(a) {
		return fmt.Errorf("the program of %s did not end", a.Name)
	}
	return nil
}
