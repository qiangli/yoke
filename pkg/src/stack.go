package src

import (
	"context"
	"fmt"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"

	ygit "github.com/qiangli/yoke/git"
)

// The dhnt/bashy stack is the superproject that mounts the OSS siblings as
// submodules. It has its own history: the running binary's release commit is
// a commit of its `bashy` submodule, never of the superproject itself.
const stackReleaseSubmodule = "bashy"

// stackSubmodules are the siblings a stack fetch hydrates. Nested submodules
// (yoke/external/*) are left alone.
var stackSubmodules = []string{"bashy", "bash", "outpost", "yoke"}

// stackTips are the refs searched for the stack's default branch: the clone's
// own HEAD first, then what `src upgrade` and a plain fetch leave behind.
var stackTips = []string{
	"HEAD",
	"refs/remotes/installation/main", "refs/remotes/installation/master",
	"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master",
}

// stackPin maps the release commit to the stack commit that carries it: the
// newest default-branch commit whose `bashy` gitlink is the release commit. A
// release that names a stack commit directly (a $BASHY_SRC_COMMIT override)
// is returned as is.
func stackPin(dir, release string) (string, error) {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return "", fmt.Errorf("src: open %s: %w", dir, err)
	}
	if plumbing.IsHash(release) {
		if _, err := r.CommitObject(plumbing.NewHash(release)); err == nil {
			return release, nil
		}
	}
	var pin string
	var newest time.Time
	for _, tip := range stackTips {
		hash, err := r.ResolveRevision(plumbing.Revision(tip))
		if err != nil {
			continue
		}
		// First parents only: that chain is the branch itself, and a pin
		// bump merged from a side branch shows in its merge commit.
		for c, err := r.CommitObject(*hash); err == nil; c, err = c.Parent(0) {
			if stackRelease(r, c.Hash) != release {
				continue
			}
			if pin == "" || c.Committer.When.After(newest) {
				pin, newest = c.Hash.String(), c.Committer.When
			}
			break
		}
	}
	if pin == "" {
		return "", fmt.Errorf("src: refusing %s: no commit on its default branch pins the %s submodule at release commit %s, so this release is not in the stack yet. Fix: retry after the %s pin is bumped in %s, or set $%s to a %s commit",
			dhntBashyCheckout, stackReleaseSubmodule, shortSHA(release), stackReleaseSubmodule, dhntBashyCheckout, commitOverrideEnv, dhntBashyCheckout)
	}
	return pin, nil
}

// stackRelease returns the `bashy` gitlink recorded by a stack commit, or "".
func stackRelease(r *gogit.Repository, commit plumbing.Hash) string {
	c, err := r.CommitObject(commit)
	if err != nil {
		return ""
	}
	tree, err := c.Tree()
	if err != nil {
		return ""
	}
	entry, err := tree.FindEntry(stackReleaseSubmodule)
	if err != nil || entry.Mode != filemode.Submodule {
		return ""
	}
	return entry.Hash.String()
}

// hydrateStack checks out the sibling submodules at the commits HEAD pins.
// With missingOnly it leaves an already-populated submodule where it is, so a
// repeated fetch never moves a sibling someone is working in.
func hydrateStack(dir string, missingOnly bool) error {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("src: open %s: %w", dir, err)
	}
	wt, err := r.Worktree()
	if err != nil {
		return err
	}
	subs, err := wt.Submodules()
	if err != nil {
		return fmt.Errorf("src: read %s submodules: %w", dhntBashyCheckout, err)
	}
	var paths []string
	for _, name := range stackSubmodules {
		for _, sub := range subs {
			cfg := sub.Config()
			if cfg.Path != name {
				continue
			}
			st, err := sub.Status()
			if err != nil {
				return fmt.Errorf("src: submodule %s: %w", name, err)
			}
			if st.Current == st.Expected || missingOnly && !st.Current.IsZero() {
				continue
			}
			if Offline() && remoteURL(cfg.URL) {
				return fmt.Errorf("src: submodule %s is not cached and BASHY_OFFLINE=1 forbids downloading it from %s. Fix: run `bashy src fetch %s` again while online",
					name, cfg.URL, dhntBashyCheckout)
			}
			paths = append(paths, name)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	res, err := ygit.Exec(context.Background(), dir, append([]string{"submodule", "update", "--init", "--"}, paths...))
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("%s", strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return fmt.Errorf("src: hydrate %s submodules: %w. Fix: run `bashy src fetch %s` again to finish them",
			dhntBashyCheckout, err, dhntBashyCheckout)
	}
	return nil
}

func remoteURL(u string) bool {
	return strings.Contains(u, "://") && !strings.HasPrefix(u, "file://") || strings.HasPrefix(u, "git@")
}

// fetchExistingStack is fetchExisting for the stack: the checkout is on this
// release when its HEAD pins the release commit, and only missing submodules
// are filled in.
func fetchExistingStack(dest, release string) (string, error) {
	rev, err := ygit.RevParse(ygit.RevParseOptions{RepoPath: dest})
	if err != nil {
		return "", fmt.Errorf("src: refusing %s: %v", dest, err)
	}
	r, err := gogit.PlainOpen(dest)
	if err != nil {
		return "", fmt.Errorf("src: refusing %s: %v", dest, err)
	}
	if rev.Hash != release && stackRelease(r, plumbing.NewHash(rev.Hash)) != release {
		return "", fmt.Errorf("src: refusing %s: checkout at %s does not pin release commit %s. Fix: move it to this release, keeping local commits, with `bashy src upgrade %s %s`",
			dest, shortSHA(rev.Hash), shortSHA(release), dhntBashyCheckout, release)
	}
	if err := ensurePristine(dest, dhntBashyCheckout); err != nil {
		return "", err
	}
	if err := hydrateStack(dest, true); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s already at %s (no-op)", dest, shortSHA(rev.Hash)), nil
}
