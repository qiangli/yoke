//go:build unix

package git

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

func ownedByCaller(path string) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil {
		return false
	}
	return ownsUID(st.Uid, os.Geteuid(), os.Getenv("SUDO_UID"))
}

func ownsUID(owner uint32, effective int, sudo string) bool {
	if uint32(effective) == owner {
		return true
	}
	if effective != 0 {
		return false
	}
	uid, err := strconv.ParseUint(sudo, 10, 32)
	return err == nil && uint32(uid) == owner
}
