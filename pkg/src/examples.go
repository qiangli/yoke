package src

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
	"github.com/go-git/go-git/v5/plumbing/object"

	ygit "github.com/qiangli/yoke/git"
)

// examplesSubmodule is the folder of the bashy repository that is a
// repository of its own (dhnt/examples), pinned as a submodule. Adapters, the
// default commands and shaped apps are read from it, so a bashy checkout is
// complete only with it. Releases before the split carry the same folder as
// plain files; they name no submodule and nothing happens here.
const examplesSubmodule = "examples"

// ensureExamplesPinned makes sure the examples commit a release pins can
// be read in dir's repository, fetching it from the submodule URL the
// release names when it is not here yet. It runs before anything moves:
// offline, a failed download, or a pin that does not exist all refuse with
// the checkout exactly as it was.
func ensureExamplesPinned(dir, repo, targetSHA string) error {
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return fmt.Errorf("src: open %s: %w", dir, err)
	}
	release, err := r.CommitObject(plumbing.NewHash(targetSHA))
	if err != nil {
		return fmt.Errorf("src: read release %s: %w", shortSHA(targetSHA), err)
	}
	return ensureExamplesObjectsIn(r, dir, repo, release)
}

// ensureStackExamplesPinned is ensureExamplesPinned through the stack: a
// stack upgrade is addressed by the bashy release it pins, whose tree pins
// the examples commit. The objects are fetched into the bashy submodule's
// own repository.
func ensureStackExamplesPinned(dir, repo, bashySHA string) error {
	subdir := filepath.Join(dir, stackReleaseSubmodule)
	sub, err := gogit.PlainOpen(subdir)
	if err != nil {
		return nil
	}
	release, err := sub.CommitObject(plumbing.NewHash(bashySHA))
	if err != nil {
		if _, ferr := ygit.Exec(context.Background(), subdir, []string{"fetch", "origin", "+refs/heads/*:refs/remotes/origin/*"}); ferr != nil {
			return nil
		}
		if release, err = sub.CommitObject(plumbing.NewHash(bashySHA)); err != nil {
			return nil
		}
	}
	return ensureExamplesObjectsIn(sub, subdir, repo, release)
}

func ensureExamplesObjectsIn(r *gogit.Repository, dir, repo string, release *object.Commit) error {
	pin, url, ok, err := pinnedExamplesOf(release)
	if err != nil || !ok {
		return err
	}
	if _, err := r.CommitObject(pin); err == nil {
		return nil
	}
	if url == "" {
		return fmt.Errorf("src: release pins examples at %s but names no submodule URL. Fix: run `bashy src fetch %s` again while online", pin, repo)
	}
	if Offline() && remoteURL(url) {
		return fmt.Errorf("src: submodule examples is not cached and BASHY_OFFLINE=1 forbids downloading it from %s. Fix: run `bashy src fetch %s` again while online", url, repo)
	}
	res, err := ygit.Exec(context.Background(), dir, []string{"fetch", url, "+refs/heads/*:refs/remotes/examples-prefetch/*"})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("%s", strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return fmt.Errorf("src: fetch pinned examples %s from %s: %w. Fix: run `bashy src fetch %s` again while online", pin, url, err, repo)
	}
	// The repository object was opened before the external fetch, so ask
	// the filesystem whether the pin arrived rather than trusting it.
	if _, err := ygit.ResolveCommit(dir, pin.String()); err != nil {
		return fmt.Errorf("src: pinned examples commit %s not found in %s after fetching it; a moved branch is not accepted. Fix: run `bashy src fetch %s` again while online", pin, url, repo)
	}
	return nil
}

// pinnedExamplesOf returns the commit a release tree pins for examples/
// and the URL its .gitmodules names, when examples/ is a submodule there.
func pinnedExamplesOf(release *object.Commit) (plumbing.Hash, string, bool, error) {
	tree, err := release.Tree()
	if err != nil {
		return plumbing.ZeroHash, "", false, err
	}
	entry, err := tree.FindEntry("examples")
	if err != nil || entry.Mode != filemode.Submodule {
		return plumbing.ZeroHash, "", false, nil
	}
	f, err := tree.File(".gitmodules")
	if err != nil {
		return entry.Hash, "", true, nil
	}
	contents, err := f.Contents()
	if err != nil {
		return plumbing.ZeroHash, "", false, err
	}
	var url string
	inSection := false
	for _, line := range strings.Split(contents, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inSection = line == `[submodule "examples"]`
			continue
		}
		if inSection {
			if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == "url" {
				url = strings.TrimSpace(v)
			}
		}
	}
	return entry.Hash, url, true, nil
}

// carryExamplesAcrossMove carries a person's own commits that touch only
// the old plain examples/ folder across a release where examples/ became
// a submodule: the delta between the old release and their tip is applied
// inside the freshly pinned submodule and committed there, and the
// checkout pointer follows. It reports false when the move does not apply
// (no transition, or the commits touch anything outside examples/).
func carryExamplesAcrossMove(home, dir, repo, oldPristine, localTip, newSHA string, commits []replayCommit) (bool, error) {
	if len(commits) == 0 {
		return false, nil
	}
	text, err := diffText(dir, oldPristine, localTip)
	if err != nil {
		return false, err
	}
	for _, f := range parseDiffFiles(text) {
		if f != examplesSubmodule && !strings.HasPrefix(f, examplesSubmodule+"/") {
			return false, nil
		}
	}
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		return false, err
	}
	oldCommit, err := r.CommitObject(plumbing.NewHash(oldPristine))
	if err != nil {
		return false, err
	}
	oldTree, err := oldCommit.Tree()
	if err != nil {
		return false, err
	}
	if entry, err := oldTree.FindEntry(examplesSubmodule); err != nil || entry.Mode == filemode.Submodule {
		return false, nil
	}
	newCommit, err := r.CommitObject(plumbing.NewHash(newSHA))
	if err != nil {
		return false, err
	}
	if _, _, pinned, err := pinnedExamplesOf(newCommit); err != nil || !pinned {
		return false, err
	}
	collect := func(commit *object.Commit) (map[string]string, error) {
		out := map[string]string{}
		tree, err := commit.Tree()
		if err != nil {
			return nil, err
		}
		sub, err := tree.Tree(examplesSubmodule)
		if err != nil {
			return out, nil
		}
		return out, sub.Files().ForEach(func(f *object.File) error {
			contents, err := f.Contents()
			if err != nil {
				return err
			}
			out[f.Name] = contents
			return nil
		})
	}
	oldFiles, err := collect(oldCommit)
	if err != nil {
		return false, err
	}
	localCommit, err := r.CommitObject(plumbing.NewHash(localTip))
	if err != nil {
		return false, err
	}
	localFiles, err := collect(localCommit)
	if err != nil {
		return false, err
	}
	if err := hydrateFetched(dir, repo, false); err != nil {
		return false, err
	}
	subdir := filepath.Join(dir, examplesSubmodule)
	changed := false
	for name, contents := range localFiles {
		if old, ok := oldFiles[name]; ok && old == contents {
			continue
		}
		target := filepath.Join(subdir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return false, err
		}
		if err := os.WriteFile(target, []byte(contents), 0o644); err != nil {
			return false, err
		}
		changed = true
	}
	for name := range oldFiles {
		if _, ok := localFiles[name]; ok {
			continue
		}
		if err := os.Remove(filepath.Join(subdir, filepath.FromSlash(name))); err != nil && !os.IsNotExist(err) {
			return false, err
		}
		changed = true
	}
	if !changed {
		return true, nil
	}
	last := commits[len(commits)-1]
	name, email := last.authorName, last.authorEmail
	if name == "" {
		name = agentName()
	}
	if email == "" {
		email = "bashy@localhost"
	}
	subject, _, _ := strings.Cut(strings.TrimSpace(last.message), "\n")
	if err := stageAll(subdir); err != nil {
		return false, err
	}
	if err := commitAll(subdir, subject, name, email); err != nil {
		return false, err
	}
	if err := stageAll(dir); err != nil {
		return false, err
	}
	if err := commitAll(dir, subject, name, email); err != nil {
		return false, err
	}
	return true, nil
}

// hydrateExamples checks out examples/ of the bashy checkout dir at the commit
// HEAD pins.
func hydrateExamples(dir string) error {
	return hydrateSubmodules(dir, "bashy", []string{examplesSubmodule}, false, true)
}

// hydrateSubmodules checks out the named submodules of dir at the commits
// HEAD pins. With missingOnly it leaves an already-populated submodule where
// it is, so a repeated fetch never moves a sibling someone is working in.
// repo is the name the person fetches it by.
func hydrateSubmodules(dir, repo string, names []string, missingOnly, refuseChanged bool) error {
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
				if missingOnly || st.Current.IsZero() || !refuseChanged {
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
	matcher := gitignore.NewMatcher(patterns)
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
		if matcher.Match(segments, false) {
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
