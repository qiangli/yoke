// Modified for yoke (Sprint 832, story d357b2789007): new file. Upstream
// go-git v5.19.3 defines fillSystemInfo/isSymlinkWindowsNonAdmin per OS
// but has no file whose build tags include aix, so worktree.go fails to
// compile there. This mirrors worktree_unix_other.go (AIX's Stat_t has
// the same Atim/Dev/Ino/Uid/Gid shape).

//go:build aix

package git

import (
	"syscall"
	"time"

	"github.com/go-git/go-git/v5/plumbing/format/index"
)

func init() {
	fillSystemInfo = func(e *index.Entry, sys interface{}) {
		if os, ok := sys.(*syscall.Stat_t); ok {
			e.CreatedAt = time.Unix(os.Atim.Unix())
			e.Dev = uint32(os.Dev)
			e.Inode = uint32(os.Ino)
			e.GID = os.Gid
			e.UID = os.Uid
		}
	}
}

func isSymlinkWindowsNonAdmin(err error) bool {
	return false
}
