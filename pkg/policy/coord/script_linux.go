package coord

import (
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// A missing /proc mount is not evidence of death.
func processStart(pid int) (string, bool) {
	if pid <= 0 || pid > 1<<31-1 {
		return "", false
	}
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", unix.Kill(pid, 0) == unix.ESRCH
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	fields := strings.Fields(s[i+1:])
	if i < 0 || len(fields) < 20 {
		return "", false
	}
	return fields[19], fields[0] == "Z" || fields[0] == "X" // start ticks, field 22
}

func processScope() (bootID, pidNamespace string) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", ""
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "", ""
	}
	return strings.TrimSpace(string(boot)), ns
}
