package git

import (
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"os"
)

func indexStatChanged(path string, e *index.Entry, _ bool, _ bool) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	modified := info.ModTime()
	return uint32(info.Size()) != e.Size || modified.Unix() != e.ModifiedAt.Unix(), nil
}

func refreshIndexStat(path string, e *index.Entry) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	e.Size, e.ModifiedAt = uint32(info.Size()), info.ModTime()
	return nil
}
