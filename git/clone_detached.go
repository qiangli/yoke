package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

// cloneDetached clones a repository whose HEAD is a commit that no branch or
// tag leads to, and leaves HEAD detached there, as git does. go-git's clone
// fetches the branches and then looks for the commit of HEAD, which it never
// asked for; here HEAD is fetched with them.
func cloneDetached(path string, opts *gogit.CloneOptions) (_ *gogit.Repository, err error) {
	entries, err := os.ReadDir(path)
	newDir := os.IsNotExist(err)
	if err != nil && !newDir {
		return nil, err
	}
	if len(entries) != 0 {
		return nil, fmt.Errorf("destination path '%s' already exists and is not an empty directory", path)
	}
	defer func() {
		if err == nil {
			return
		}
		if newDir {
			_ = os.RemoveAll(path)
			return
		}
		written, _ := os.ReadDir(path)
		for _, e := range written {
			_ = os.RemoveAll(filepath.Join(path, e.Name()))
		}
	}()
	repo, err := gogit.PlainInit(path, false)
	if err != nil {
		return nil, err
	}
	remote, err := repo.CreateRemote(&config.RemoteConfig{Name: gogit.DefaultRemoteName, URLs: []string{opts.URL}})
	if err != nil {
		return nil, err
	}
	held := plumbing.NewRemoteHEADReferenceName(gogit.DefaultRemoteName)
	specs := append([]config.RefSpec{config.RefSpec("+HEAD:" + held.String())}, remote.Config().Fetch...)
	if err := remote.Fetch(&gogit.FetchOptions{
		RefSpecs: specs, Depth: opts.Depth, Auth: opts.Auth, Progress: opts.Progress, Tags: opts.Tags,
	}); err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
		return nil, err
	}
	head, err := repo.Reference(held, true)
	if err != nil {
		return nil, err
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return nil, err
	}
	if err := repo.Storer.RemoveReference(held); err != nil {
		return nil, err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, commit.Hash)); err != nil {
		return nil, err
	}
	if opts.NoCheckout {
		return repo, nil
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	return repo, hardReset(repo, wt, commit)
}
