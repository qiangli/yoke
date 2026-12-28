package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
)

// trackBranch records what a new branch follows, as git does for one that
// starts at a branch of a remote (branch.autoSetupMerge), and returns git's
// line about it. start is the start point as it was given.
func trackBranch(repo *gogit.Repository, branch, start string) (string, error) {
	auto, _ := configValue(repo, "branch", "autosetupmerge")
	auto = strings.ToLower(auto)
	switch auto {
	case "false", "no", "off", "0", "inherit":
		return "", nil
	}
	cfg, err := repo.Config()
	if err != nil {
		return "", err
	}
	remote, merge, shown := "", plumbing.ReferenceName(""), ""
	name := strings.TrimPrefix(strings.TrimPrefix(start, "refs/"), "remotes/")
	_, tagErr := repo.Reference(plumbing.NewTagReferenceName(start), false)
	_, headErr := repo.Reference(plumbing.NewBranchReferenceName(start), false)
	if tagErr != nil && headErr != nil {
		for r := range cfg.Remotes {
			short, ok := strings.CutPrefix(name, r+"/")
			if !ok || short == "HEAD" {
				continue
			}
			if _, err := repo.Reference(plumbing.NewRemoteReferenceName(r, short), false); err != nil {
				continue
			}
			if remote != "" {
				return "", nil // two remotes could be meant
			}
			remote, merge, shown = r, plumbing.NewBranchReferenceName(short), r+"/"+short
		}
	}
	if remote == "" && auto == "always" && tagErr != nil {
		if short := strings.TrimPrefix(start, "refs/heads/"); short != branch {
			if _, err := repo.Reference(plumbing.NewBranchReferenceName(short), false); err == nil {
				remote, merge, shown = ".", plumbing.NewBranchReferenceName(short), short
			}
		}
	}
	if remote == "" || auto == "simple" && merge.Short() != branch {
		return "", nil
	}
	b := &config.Branch{Name: branch, Remote: remote, Merge: merge}
	how := ""
	if rebase, _ := configValue(repo, "branch", "autosetuprebase"); rebase == "always" || rebase == "remote" && remote != "." || rebase == "local" && remote == "." {
		b.Rebase, how = "true", " by rebasing"
	}
	if cfg.Branches == nil {
		cfg.Branches = map[string]*config.Branch{}
	}
	cfg.Branches[branch] = b
	if err := repo.SetConfig(cfg); err != nil {
		return "", err
	}
	return fmt.Sprintf("branch '%s' set up to track '%s'%s.\n", branch, shown, how), nil
}

// guessRemoteBranch returns the start point for a name that is no branch and no
// revision here but is a branch of one remote: `git checkout NAME` makes it.
func guessRemoteBranch(repo *gogit.Repository, name string) (start string, refused *ExecResult) {
	if guess, set := configValue(repo, "checkout", "guess"); set {
		switch strings.ToLower(guess) {
		case "false", "no", "off", "0":
			return "", nil
		}
	}
	if name == "HEAD" || plumbing.NewBranchReferenceName(name).Validate() != nil {
		return "", nil
	}
	cfg, err := repo.Config()
	if err != nil {
		return "", nil
	}
	var at []string
	for r := range cfg.Remotes {
		if _, err := repo.Reference(plumbing.NewRemoteReferenceName(r, name), false); err == nil {
			at = append(at, r)
		}
	}
	if len(at) > 1 {
		preferred, _ := configValue(repo, "checkout", "defaultremote")
		for _, r := range at {
			if r == preferred {
				return r + "/" + name, nil
			}
		}
		return "", &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf(`hint: If you meant to check out a remote tracking branch on, e.g. 'origin',
hint: you can do so by fully qualifying the name with the --track option:
hint:
hint:     git checkout --track origin/<name>
hint:
hint: If you'd like to always have checkouts of an ambiguous <name> prefer
hint: one remote, e.g. the 'origin' remote, consider setting
hint: checkout.defaultRemote=origin in your config.
fatal: '%s' matched multiple (%d) remote tracking branches
`, name, len(at))}
	}
	if len(at) == 0 {
		return "", nil
	}
	return at[0] + "/" + name, nil
}

// cloneUnborn clones a repository whose HEAD names a branch without a commit:
// an empty one, or one whose branches have other names. Nothing is checked out.
func cloneUnborn(opts CloneOptions, o *gogit.CloneOptions, empty bool) (_ *Result, err error) {
	branch := bundleDefaultBranch()
	if source, err := openLinked(opts.URL, false); err == nil {
		if head, err := source.Reference(plumbing.HEAD, false); err == nil && head.Type() == plumbing.SymbolicReference && head.Target().IsBranch() {
			branch = head.Target()
		}
	}
	_, statErr := os.Stat(opts.Path)
	defer func() {
		if err != nil {
			_ = os.RemoveAll(filepath.Join(opts.Path, ".git"))
			if os.IsNotExist(statErr) {
				_ = os.Remove(opts.Path)
			}
		}
	}()
	repo, err := gogit.PlainInitWithOptions(opts.Path, &gogit.PlainInitOptions{InitOptions: gogit.InitOptions{DefaultBranch: branch}})
	if err != nil {
		return nil, err
	}
	remote, err := repo.CreateRemote(&config.RemoteConfig{Name: gogit.DefaultRemoteName, URLs: []string{opts.URL}})
	if err != nil {
		return nil, err
	}
	warning := "warning: You appear to have cloned an empty repository.\n"
	if !empty {
		warning = "warning: remote HEAD refers to nonexistent ref, unable to checkout\n"
		if err := remote.Fetch(&gogit.FetchOptions{Depth: o.Depth, Auth: o.Auth, Progress: o.Progress, Tags: gogit.AllTags}); err != nil && !errors.Is(err, gogit.NoErrAlreadyUpToDate) {
			return nil, err
		}
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	cfg.Branches[branch.Short()] = &config.Branch{Name: branch.Short(), Remote: gogit.DefaultRemoteName, Merge: branch}
	if err := repo.SetConfig(cfg); err != nil {
		return nil, err
	}
	opts.NoCheckout = true
	res, err := cloneResult(repo, opts)
	if err == nil {
		res.Warnings = warning
	}
	return res, err
}
