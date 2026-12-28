package git

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	rawcfg "github.com/go-git/go-git/v5/plumbing/format/config"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

// CheckoutStatus applies the same file mode, line ending and exclusion rules
// to a managed checkout as native status. Older Windows submodules may still
// lack the checkout setting written by clone and submodule update.
func CheckoutStatus(r *gogit.Repository) (gogit.Status, error) {
	if err := configureCheckoutMode(r); err != nil {
		return nil, err
	}
	w, err := r.Worktree()
	if err != nil {
		return nil, err
	}
	return worktreeStatus(w)
}

// worktreeStatus is Worktree.Status with two divergences from host git
// closed; every native verb that reads status goes through it.
//
//   - Exclude files: go-git's worktree filesystem cannot open
//     .git/info/exclude (and never reads core.excludesFile), so excluded
//     files surfaced as untracked — and native `git clean -f` deleted them.
//     The same ignore lookup serves status and check-ignore.
//   - Submodules: go-git compares a gitlink only for submodules registered
//     in .git/config; an unregistered checkout gets its expected hash, so a
//     moved pin was invisible. Host git inspects any checkout at the path.
func worktreeStatus(w *gogit.Worktree) (gogit.Status, error) {
	repo, _ := openRepo(w.Filesystem.Root())
	return repositoryWorktreeStatus(repo, w)
}

func repositoryWorktreeStatus(repo *gogit.Repository, w *gogit.Worktree) (gogit.Status, error) {
	root := w.Filesystem.Root()
	restore, err := useIgnoreLookup(w)
	if err != nil {
		return nil, err
	}
	defer restore()
	st, err := w.Status()
	if err != nil {
		return nil, err
	}
	// Traversal stops at a nested checkout. Its indexed descendants can
	// therefore look deleted even when their working files still exist.
	for name, fs := range st {
		if fs.Worktree == gogit.Deleted {
			if parent := nestedParent(root, name); parent != "" && parent != name {
				return nil, fmt.Errorf("indexed path %s belongs to a nested repository", name)
			}
		}
	}
	if repo != nil {
		markMovedSubmodules(repo, root, st)
		for _, fs := range st {
			if fs.Worktree == gogit.Modified {
				dropConfigClean(repo, root, st)
				break
			}
		}
	}
	return st, nil
}

func useIgnoreLookup(w *gogit.Worktree) (func(), error) {
	lookup, err := newIgnoreLookup(w.Filesystem.Root())
	if err != nil {
		return nil, err
	}
	saved := w.IsIgnored
	w.IsIgnored = lookup.ignored
	return func() { w.IsIgnored = saved }, nil
}

func (l *ignoreLookup) ignored(name string, dir bool) (bool, error) {
	_, result, err := l.match(name, dir)
	return result == gitignore.Exclude, err
}

func submoduleIgnoreMode(repo *gogit.Repository, root, subPath string) string {
	if repo != nil {
		if cfg, err := repo.Config(); err == nil {
			if v := strings.ToLower(strings.TrimSpace(cfg.Raw.Section("diff").Option("ignoreSubmodules"))); v != "" {
				return v
			}
			for _, sub := range cfg.Raw.Section("submodule").Subsections {
				if sub.Name == subPath || sub.Option("path") == subPath {
					if v := strings.ToLower(strings.TrimSpace(sub.Option("ignore"))); v != "" {
						return v
					}
				}
			}
		}
	}
	if root != "" {
		if data, err := os.ReadFile(filepath.Join(root, ".gitmodules")); err == nil {
			gm := rawcfg.New()
			if rawcfg.NewDecoder(bytes.NewReader(data)).Decode(gm) == nil {
				for _, sub := range gm.Section("submodule").Subsections {
					if sub.Name == subPath || sub.Option("path") == subPath {
						if v := strings.ToLower(strings.TrimSpace(sub.Option("ignore"))); v != "" {
							return v
						}
					}
				}
			}
		}
	}
	return ""
}

// markMovedSubmodules reconciles gitlink worktree entries against disk so
// unregistered gitlinks (absent from .gitmodules) never look deleted or
// leak inner files, while moved pins and ignoreSubmodules match host git.
func markMovedSubmodules(repo *gogit.Repository, root string, st gogit.Status) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return
	}
	for _, e := range idx.Entries {
		if e.Stage != 0 || e.Mode != filemode.Submodule {
			continue
		}
		prefix := e.Name + "/"
		for k := range st {
			if strings.HasPrefix(k, prefix) {
				delete(st, k)
			}
		}
		ignore := submoduleIgnoreMode(repo, root, e.Name)
		subDir := filepath.Join(root, filepath.FromSlash(e.Name))
		wtCode := gogit.Unmodified
		if ignore != "all" {
			fi, statErr := os.Lstat(subDir)
			switch {
			case os.IsNotExist(statErr):
				wtCode = gogit.Deleted
			case statErr == nil && !fi.IsDir():
				wtCode = gogit.Modified
			case statErr == nil && fi.IsDir():
				if _, gerr := os.Stat(filepath.Join(subDir, ".git")); gerr == nil {
					if sub, oerr := openCheckout(subDir); oerr == nil {
						if head, herr := sub.Head(); herr == nil && head.Hash() != e.Hash {
							wtCode = gogit.Modified
						}
					}
				}
			}
		}
		if fs, ok := st[e.Name]; ok {
			fs.Worktree = wtCode
			if fs.Staging == gogit.Unmodified && fs.Worktree == gogit.Unmodified {
				delete(st, e.Name)
			}
		} else if wtCode != gogit.Unmodified {
			st[e.Name] = &gogit.FileStatus{Staging: gogit.Unmodified, Worktree: wtCode}
		}
	}
}

// openCheckout opens the repository whose worktree root is exactly dir
// (no upward search — a submodule path without a checkout must not
// resolve to the superproject), alternates-aware like openRepo.
func openCheckout(dir string) (*gogit.Repository, error) {
	r, err := openLinked(dir, false)
	if err != nil {
		return nil, err
	}
	return withAlternates(r), nil
}
