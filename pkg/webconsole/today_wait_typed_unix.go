// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build !windows

package webconsole

import (
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// typedWithin reports whether a person typed in the terminal window of this
// process lately: a terminal's access time is its last key, as w(1) reads it.
func typedWithin(pid int, now time.Time, d time.Duration) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("ps", "-o", "tty=", "-p", strconv.Itoa(pid)).Output()
	name := strings.TrimSpace(string(out))
	if err != nil || name == "" || strings.HasPrefix(name, "?") {
		return false
	}
	return ttyTypedWithin("/dev/"+name, now, d)
}

func ttyTypedWithin(path string, now time.Time, d time.Duration) bool {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		return false
	}
	sec, nsec := st.Atim.Unix()
	return now.Sub(time.Unix(sec, nsec)) < d
}
