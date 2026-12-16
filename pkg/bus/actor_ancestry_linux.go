//go:build linux

package bus

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func parentProcessID(pid int) (int, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, false
	}
	// comm is parenthesized and may contain spaces or ')' characters. The
	// fields following its final ')' begin with state, then ppid.
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return 0, false
	}
	fields := strings.Fields(string(b[i+1:]))
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

func processName(pid int) (string, bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "", false
	}
	name := strings.TrimSpace(string(b))
	return name, name != ""
}

// Test the harness's controlling terminal, not the possibly piped command.
func harnessAttended(pid int) bool {
	path := fmt.Sprintf("/proc/%d", pid)
	var stat syscall.Stat_t
	if syscall.Stat(path, &stat) != nil || int(stat.Uid) != os.Getuid() {
		return false
	}
	data, err := os.ReadFile(path + "/stat")
	end := strings.LastIndexByte(string(data), ')')
	if err != nil || end < 0 {
		return false
	}
	fields := strings.Fields(string(data[end+1:]))
	return len(fields) > 5 && fields[4] != "0" && fields[2] == fields[5]
}

func init() {
	processCommand = linuxCommand
	processInvokedName = func(pid int) (string, bool) {
		_, args := linuxCommand(pid)
		if len(args) == 0 {
			return "", false
		}
		return args[0], args[0] != ""
	}
}

func linuxCommand(pid int) (string, []string) {
	dir := fmt.Sprintf("/proc/%d/", pid)
	exe, _ := os.Readlink(dir + "exe")
	f, err := os.Open(dir + "cmdline")
	if err != nil {
		return exe, nil
	}
	defer f.Close()
	var data [4096]byte
	n, _ := f.Read(data[:])
	return strings.TrimSuffix(exe, " (deleted)"), commandPrefix(data[:n], 3)
}
