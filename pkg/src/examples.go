package src

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"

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
			if st.Current == st.Expected {
				// At the pinned commit is not enough: changed content
				// inside the submodule is refused, never silently kept.
				// With missingOnly a populated sibling is left exactly
				// where it is, work in progress included.
				if missingOnly || st.Current.IsZero() {
					continue
				}
				sub, err := gogit.PlainOpen(filepath.Join(dir, name))
				if err != nil {
					return fmt.Errorf("src: submodule %s: %w", name, err)
				}
				wt, err := sub.Worktree()
				if err != nil {
					return err
				}
				status, err := wt.Status()
				if err != nil {
					return fmt.Errorf("src: submodule %s: %w", name, err)
				}
				if !status.IsClean() {
					return fmt.Errorf("src: submodule %s has local changes at the pinned commit. Fix: review them with `git -C %s status`, then keep or discard them before fetching again", name, filepath.Join(dir, name))
				}
				continue
			}
			if missingOnly && !st.Current.IsZero() {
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
	for _, name := range paths {
		if err := preserveIgnored(dir, name); err != nil {
			return err
		}
	}
	return nil
}

// preserveIgnored keeps files the superproject ignored (build output and
// the like) ignored inside a submodule that replaced the plain folder:
// the folder's own repository does not inherit the superproject's
// .gitignore, so without this the preserved output would make the
// submodule, and with it the checkout, read as modified. The patterns are
// recorded in the submodule's info/exclude, which changes no tracked file.
func preserveIgnored(dir, name string) error {
	raw, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var patterns []gitignore.Pattern
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		patterns = append(patterns, gitignore.ParsePattern(line, nil))
	}
	if len(patterns) == 0 {
		return nil
	}
	subdir := filepath.Join(dir, name)
	var ignored []string
	err = filepath.WalkDir(subdir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		segments := strings.Split(filepath.ToSlash(rel), "/")
		if gitignore.NewMatcher(patterns).Match(segments, false) {
			ignored = append(ignored, strings.TrimPrefix(filepath.ToSlash(rel), name+"/"))
		}
		return nil
	})
	if err != nil || len(ignored) == 0 {
		return err
	}
	gitdir := subdir
	if raw, err := os.ReadFile(filepath.Join(subdir, ".git")); err == nil {
		if target, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "gitdir: "); ok {
			gitdir = target
			if !filepath.IsAbs(gitdir) {
				gitdir = filepath.Join(subdir, gitdir)
			}
		}
	} else {
		gitdir = filepath.Join(subdir, ".git")
	}
	exclude := filepath.Join(gitdir, "info", "exclude")
	existing, _ := os.ReadFile(exclude)
	var add []string
	for _, rel := range ignored {
		line := "/" + rel
		if !strings.Contains(string(existing), line+"\n") {
			add = append(add, line)
		}
	}
	if len(add) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString(strings.Join(add, "\n") + "\n")
	return err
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
		// A stack whose bashy submodule is not there has no examples to
		// fill; only follow into it when it was actually checked out.
		releaseDir := filepath.Join(dir, stackReleaseSubmodule)
		if _, err := os.Stat(releaseDir); err != nil {
			return nil
		}
		return hydrateExamples(releaseDir)
	case repo == "bashy" || alias == "bashy":
		return hydrateExamples(dir)
	}
	return nil
}
