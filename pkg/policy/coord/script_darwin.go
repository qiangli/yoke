package coord

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// The second result means proven dead. Access errors are inconclusive.
func processStart(pid int) (string, bool) {
	if pid <= 0 || pid > 1<<31-1 {
		return "", false
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || k.Proc.P_pid != int32(pid) {
		return "", unix.Kill(pid, 0) == unix.ESRCH
	}
	if k.Proc.P_stat == 5 { // SZOMB
		return "", true
	}
	t := k.Proc.P_starttime
	if t.Sec == 0 {
		return "", false
	}
	return fmt.Sprintf("%d.%06d", t.Sec, t.Usec), false
}

func processScope() (bootID, pidNamespace string) {
	// launchd (PID 1) starts once per boot. Its kernel start time is
	// available even where the boot UUID sysctl is restricted.
	boot, _ := processStart(1)
	return boot, ""
}
