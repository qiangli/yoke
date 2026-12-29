//go:build !unix && !windows

package git

import (
	"os"

	"github.com/go-git/go-git/v5/plumbing/format/index"
)

func indexStatChanged(string, *index.Entry, bool, bool) (bool, error) {
	return false, ErrUnsupported
}

func refreshIndexStat(path string, e *index.Entry) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	e.Size, e.ModifiedAt = uint32(info.Size()), info.ModTime()
	return nil
}
