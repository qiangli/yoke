package src

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"

	ygit "github.com/qiangli/yoke/git"
)

// examplesSubmodule is the folder of the bashy repository that is a
// repository of its own (dhnt/examples), pinned as a submodule. Adapters, the
// default commands and shaped apps are read from it, so a bashy checkout is
// complete only with it. Releases before the split carry the same folder as
// plain files; they name no submodule and nothing happens here.
const examplesSubmodule = "examples"

// hydrateExamples checks out examples/ of the bashy checkout dir at the commit
// HEAD pins.
func hydrateExamples(dir string) error {
	return hydrateSubmodules(dir, "bashy", []string{examplesSubmodule}, false)
}

// hydrateSubmodules checks out the named submodules of dir at the commits
// HEAD pins. With missingOnly it leaves an already-populated submodule where
// it is, so a repeated fetch never moves a sibling someone is working in.
// repo is the name the person fetches it by.
func hydrateSubmodules(dir, repo string, names []string, missingOnly bool) error {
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
		return fmt.Errorf("src: read %s submodules: %w", repo, err)
	}
	var paths []string
	for _, name := range names {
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
					name, cfg.URL, repo)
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
		return fmt.Errorf("src: hydrate %s submodules: %w. Fix: run `bashy src fetch %s` again to finish them", repo, err, repo)
	}
	return nil
}

// hydrateFetched completes a checkout that a fetch or an upgrade left at dir:
// bashy gets its examples, the stack gets its siblings and then the examples
// of its bashy.
func hydrateFetched(dir, repo string, missingOnly bool) error {
	switch alias, _ := aliasForPath(repo); {
	case repo == dhntBashyCheckout:
		if err := hydrateStack(dir, missingOnly); err != nil {
			return err
		}
		return hydrateExamples(filepath.Join(dir, stackReleaseSubmodule))
	case repo == "bashy" || alias == "bashy":
		return hydrateExamples(dir)
	}
	return nil
}
