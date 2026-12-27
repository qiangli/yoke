// Modified for yoke; the changes are described in README.yoke.md.

//go:build !windows

package dotgit

import (
	"github.com/go-git/go-billy/v5"
	"github.com/go-git/go-git/v5/utils/trace"
)

func fixPermissions(fs billy.Filesystem, path string) {
	if chmodFS, ok := fs.(billy.Chmod); ok {
		fi, err := fs.Stat(path)
		if err == nil {
			err = chmodFS.Chmod(path, fi.Mode().Perm()&0o444)
		}
		if err != nil {
			trace.General.Printf("failed to chmod %s: %v", path, err)
		}
	}
}

func isReadOnly(fs billy.Filesystem, path string) (bool, error) {
	fi, err := fs.Stat(path)
	if err != nil {
		return false, err
	}

	return fi.Mode().Perm()&0222 == 0, nil
}
