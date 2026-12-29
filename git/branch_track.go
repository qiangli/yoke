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

// trackingSource names the remote whose branch is kept under ref, by the fetch
// refspecs of the remotes. It returns nothing when no remote or several do.
func trackingSource(cfg *config.Config, ref plumbing.ReferenceName) (remote string, merge plumbing.ReferenceName) {
	for name, r := range cfg.Remotes {
		for _, spec := range r.Fetch {
			if spec.ValidateFetch() != nil || spec.IsExactSHA1() || !strings.Contains(string(spec), ":") {
				continue
			}
			back := config.RefSpec(strings.TrimPrefix(string(spec), "+")).Reverse()
			if back.Validate() != nil || !back.Match(ref) {
				continue
			}
			if remote != "" && remote != name {
				return "", ""
			}
			remote, merge = name, back.Dst(ref)
		}
	}
	return remote, merge
}

// tracking is what a new branch will follow: git's line about it, and the
// settings, locked and ready. A command commits them after it has moved.
type tracking struct {
	text    string
	pending *pendingConfig
}

func (t *tracking) commit() (string, error) {
	if t.pending == nil {
		return "", nil
	}
	return t.text, t.pending.commit()
}

func (t *tracking) drop() { t.pending.drop() }

// branchTracking prepares what a new branch follows, as git does for one that
// starts at a branch of a remote (branch.autoSetupMerge). start is the start
// point as it was given. Nothing is changed yet, so a refusal leaves
// everything as it was.
func branchTracking(repo *gogit.Repository, dir, branch, start string) (*tracking, error) {
	none := &tracking{}
	// The reference that start names, if it names only one.
	var from plumbing.ReferenceName
	for _, at := range []string{"", "refs/", "refs/tags/", "refs/heads/", "refs/remotes/"} {
		full := plumbing.ReferenceName(at + start)
		if !strings.HasPrefix(string(full), "refs/") || full.Validate() != nil {
			continue
		}
		if ref, err := repo.Reference(full, false); err == nil {
			if from != "" {
				return nil, fmt.Errorf("ambiguous object name: '%s'", start)
			}
			from = full
			if ref.Type() == plumbing.SymbolicReference {
				from = ref.Target()
			}
		}
	}
	if from == "" {
		if ref, err := repo.Reference(plumbing.ReferenceName("refs/remotes/"+start+"/HEAD"), false); err != nil || ref.Type() != plumbing.SymbolicReference {
			return none, nil
		} else {
			from = ref.Target()
		}
	}
	auto, _ := configValue(repo, "branch", "autosetupmerge")
	auto = strings.ToLower(auto)
	switch auto {
	case "false", "no", "off", "0", "inherit":
		return none, nil
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	remote, merge := trackingSource(cfg, from)
	if remote == "" && auto == "always" && from.IsBranch() && from.Short() != branch {
		remote, merge = ".", from
	}
	if remote == "" || auto == "simple" && merge.Short() != branch {
		return none, nil
	}
	set := [][2]string{{"remote", remote}, {"merge", merge.String()}}
	how := ""
	if rebase, _ := configValue(repo, "branch", "autosetuprebase"); rebase == "always" || rebase == "remote" && remote != "." || rebase == "local" && remote == "." {
		set, how = append(set, [2]string{"rebase", "true"}), " by rebasing"
	}
	pending, err := prepareBranchConfig(dir, branch, set)
	if err != nil {
		return nil, err
	}
	shown := strings.TrimPrefix(strings.TrimPrefix(from.String(), "refs/heads/"), "refs/remotes/")
	return &tracking{pending: pending, text: fmt.Sprintf("branch '%s' set up to track '%s'%s.\n", branch, shown, how)}, nil
}

func prepareBranchConfig(dir, branch string, set [][2]string) (*pendingConfig, error) {
	path, err := localConfigPath(dir)
	if err != nil {
		return nil, err
	}
	return prepareConfig(path, func(data []byte) ([]byte, error) {
		for _, kv := range set {
			if data, err = editConfig(data, "branch", branch, kv[0], kv[1], false); err != nil {
				return nil, fmt.Errorf("branch.%s.%s has several values", branch, kv[0])
			}
		}
		return data, nil
	})
}

// setBranchConfig writes settings of one branch and nothing else.
func setBranchConfig(dir, branch string, set [][2]string) error {
	pending, err := prepareBranchConfig(dir, branch, set)
	if err != nil {
		return err
	}
	defer pending.drop()
	return pending.commit()
}

// dropConfigSection removes one section from the settings of a repository.
func dropConfigSection(dir, section, sub string) (bool, error) {
	path, err := localConfigPath(dir)
	if err != nil {
		return false, err
	}
	found := false
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		data, found, err = removeConfigSection(data, section, sub)
		return data, err
	})
	if err != nil {
		return false, err
	}
	defer pending.drop()
	if !found {
		return false, nil
	}
	return true, pending.commit()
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
	at := map[string]string{} // remote → where its branch is kept here
	branch := plumbing.NewBranchReferenceName(name)
	for r, remote := range cfg.Remotes {
		for _, spec := range remote.Fetch {
			if spec.ValidateFetch() != nil || spec.IsExactSHA1() || !strings.Contains(string(spec), ":") || !spec.Match(branch) {
				continue
			}
			if dst := spec.Dst(branch); dst != "" {
				if _, err := repo.Reference(dst, false); err == nil {
					at[r] = dst.String()
				}
			}
		}
	}
	if len(at) > 1 {
		preferred, _ := configValue(repo, "checkout", "defaultremote")
		if ref := at[preferred]; ref != "" {
			return ref, nil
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
	for _, ref := range at {
		return ref, nil // in full: a tag or a branch may have the short name
	}
	return "", nil
}

// cloneUnborn clones a repository whose HEAD names a branch without a commit:
// an empty one, or one whose branches have other names. Nothing is checked out.
func cloneUnborn(opts CloneOptions, o *gogit.CloneOptions, empty bool) (_ *Result, err error) {
	branch := bundleDefaultBranch()
	if source, err := openLinkedAt(opts.URL, false); err == nil {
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
	if err := setBranchConfig(opts.Path, branch.Short(), [][2]string{{"remote", gogit.DefaultRemoteName}, {"merge", branch.String()}}); err != nil {
		return nil, err
	}
	opts.NoCheckout = true
	res, err := cloneResult(repo, opts)
	if err == nil {
		res.Warnings = warning
	}
	return res, err
}

// trackingRefusal is the answer when the settings cannot be written.
func trackingRefusal(err error) *ExecResult {
	return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}
}

// addRemote writes the section of a new remote; res is the refusal, if any.
func addRemote(repo *gogit.Repository, dir, name, url string) (res *ExecResult) {
	c := &config.RemoteConfig{Name: name, URLs: []string{url}}
	if err := c.Validate(); err != nil {
		return trackingRefusal(err)
	}
	cfg, err := repo.Config()
	if err != nil {
		return trackingRefusal(err)
	}
	if _, ok := cfg.Remotes[name]; ok {
		return &ExecResult{Stderr: fmt.Sprintf("error: remote %s already exists.\n", name), ExitCode: 3}
	}
	path, err := localConfigPath(dir)
	if err != nil {
		return trackingRefusal(err)
	}
	pending, err := prepareConfig(path, func(data []byte) ([]byte, error) {
		if data, err = editConfig(data, "remote", name, "url", url, false); err != nil {
			return nil, err
		}
		return editConfig(data, "remote", name, "fetch", c.Fetch[0].String(), false)
	})
	if err != nil {
		return trackingRefusal(err)
	}
	defer pending.drop()
	if err := pending.commit(); err != nil {
		return trackingRefusal(err)
	}
	return nil
}
