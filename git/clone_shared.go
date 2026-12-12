package git

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// cloneShared supplies the alternates reader BEFORE the initial fetch. With
// PlainClone's confined reader, go-git writes an alternates file but cannot
// find the borrowed objects, so it needlessly transfers the entire pack.
func cloneShared(path string, opts *gogit.CloneOptions) (*gogit.Repository, error) {
	source, err := filepath.Abs(opts.URL)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(source)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("shared clone requires a local repository directory: %s", opts.URL)
	}
	options := *opts
	options.URL = source
	entries, err := os.ReadDir(path)
	existed := err == nil
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("destination path '%s' already exists and is not an empty directory", path)
	}
	// Absolute alternates are resolved against their source volume, including
	// when the destination is on another Windows drive.
	root := filepath.VolumeName(source) + string(filepath.Separator)
	store := filesystem.NewStorageWithOptions(osfs.New(filepath.Join(path, ".git")), cache.NewObjectLRUDefault(), filesystem.Options{
		AlternatesFS: osfs.New(root),
	})
	repo, err := gogit.Clone(store, osfs.New(path), &options)
	if err != nil {
		if existed {
			children, _ := os.ReadDir(path)
			for _, child := range children {
				_ = os.RemoveAll(filepath.Join(path, child.Name()))
			}
		} else {
			_ = os.RemoveAll(path)
		}
	}
	return repo, err
}
