//go:build unix

package git

import (
	"time"

	"github.com/go-git/go-git/v5/plumbing/format/index"
	"golang.org/x/sys/unix"
)

func indexStatChanged(path string, e *index.Entry, trustCTime, minimal bool) (bool, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return false, err
	}
	matches := func(current unix.Timespec, saved time.Time) bool {
		sec, nsec := current.Unix()
		return sec == saved.Unix() && (minimal || nsec == int64(saved.Nanosecond()))
	}
	return !matches(st.Mtim, e.ModifiedAt) ||
		(trustCTime && !matches(st.Ctim, e.CreatedAt)) || uint32(st.Size) != e.Size ||
		(!minimal && (uint32(st.Ino) != e.Inode || st.Uid != e.UID || st.Gid != e.GID)), nil
}

func refreshIndexStat(path string, e *index.Entry) error {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return err
	}
	e.CreatedAt = time.Unix(st.Ctim.Unix())
	e.ModifiedAt = time.Unix(st.Mtim.Unix())
	e.Dev, e.Inode = uint32(st.Dev), uint32(st.Ino)
	e.UID, e.GID, e.Size = st.Uid, st.Gid, uint32(st.Size)
	return nil
}
