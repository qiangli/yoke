package git

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"

	"github.com/go-git/go-git/v5/plumbing/format/index"
)

// errInSubmodule refuses a path that belongs to a submodule's own index.
type errInSubmodule struct{ path, sub string }

func (e *errInSubmodule) Error() string {
	return fmt.Sprintf("Pathspec '%s' is in submodule '%s'. Run git add in '%s' and commit there, then git add %s here", e.path, e.sub, e.sub, e.sub)
}

// addPath stages path (relative to the repository root, "." for everything) as
// wt.Add does, and records the checked-out commit of every submodule it
// covers. go-git has no notion of adding a gitlink: it takes the submodule's
// directory for a plain one, and stages nothing or fails reading it as a file.
func addPath(repo *gogit.Repository, wt *gogit.Worktree, path string) error {
	root := wt.Filesystem.Root()
	name := filepath.ToSlash(filepath.Clean(path))
	restore, err := useIgnoreLookup(wt)
	if err != nil {
		return err
	}
	defer restore()
	links, err := checkedOutGitlinks(repo, root)
	if err != nil {
		return err
	}
	covered := links[:0:0]
	for _, link := range links {
		switch {
		case name == link:
			if _, err := collapseUnmerged(repo, root, name); err != nil {
				return err
			}
			return stageGitlinks(repo, root, []string{link})
		case strings.HasPrefix(name, link+"/"):
			return &errInSubmodule{path: name, sub: link}
		case name == "." || strings.HasPrefix(link, name+"/"):
			covered = append(covered, link)
		}
	}
	gone, err := collapseUnmerged(repo, root, name)
	if err != nil {
		return err
	}
	if len(gone) > 0 {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err != nil && !tracked(repo, name) {
			return nil // its removal is staged
		}
	}
	if len(covered) == 0 {
		_, err := wt.Add(path)
		return err
	}
	st, err := worktreeStatus(wt)
	if err != nil {
		return err
	}
	for file, fs := range st {
		if fs.Worktree == gogit.Unmodified || slices.Contains(covered, file) {
			continue
		}
		if name != "." && !strings.HasPrefix(file, name+"/") {
			continue
		}
		if err := wt.AddWithOptions(&gogit.AddOptions{Path: file, SkipStatus: true}); err != nil {
			return err
		}
	}
	return stageGitlinks(repo, root, covered)
}

// collapseUnmerged makes one merged entry of the conflict stages of name, or of
// everything below it, before go-git stages the file: go-git changes the first
// entry it finds and leaves the others, so the path stayed unmerged. Adding a
// path is what resolves it. The entry is our side until the file is staged. A
// path with no file on disk is dropped and returned in gone.
func collapseUnmerged(repo *gogit.Repository, root, name string) (gone []string, err error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	picked := map[string]*index.Entry{}
	kept := idx.Entries[:0:0]
	for _, e := range idx.Entries {
		if e.Stage == 0 || name != "." && e.Name != name && !strings.HasPrefix(e.Name, name+"/") {
			kept = append(kept, e)
			continue
		}
		if have := picked[e.Name]; have != nil {
			if e.Stage == index.OurMode {
				have.Hash, have.Mode = e.Hash, e.Mode
			}
			continue
		}
		if fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Name))); err != nil || fi.IsDir() && e.Mode != filemode.Submodule {
			if !slices.Contains(gone, e.Name) {
				gone = append(gone, e.Name)
			}
			continue
		}
		merged := &index.Entry{Name: e.Name, Hash: e.Hash, Mode: e.Mode}
		picked[e.Name] = merged
		kept = append(kept, merged)
	}
	if len(picked) == 0 && len(gone) == 0 {
		return nil, nil
	}
	idx.Entries, idx.Cache = kept, nil
	return gone, repo.Storer.SetIndex(idx)
}

// tracked reports whether the index has name or something below it.
func tracked(repo *gogit.Repository, name string) bool {
	idx, err := repo.Storer.Index()
	return err != nil || slices.ContainsFunc(idx.Entries, func(e *index.Entry) bool {
		return e.Name == name || strings.HasPrefix(e.Name, name+"/")
	})
}

// checkedOutGitlinks lists the index's gitlinks that are directories on disk.
// One that is gone or was replaced by a file is staged like any other path.
func checkedOutGitlinks(repo *gogit.Repository, root string) ([]string, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	var links []string
	for _, e := range idx.Entries {
		if e.Mode != filemode.Submodule {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Name))); err == nil && fi.IsDir() {
			links = append(links, e.Name)
		}
	}
	return links, nil
}

// stageGitlinks points the named gitlinks at the commit checked out in each.
// Without a checkout (an empty directory) the recorded commit stands, as in
// host git.
func stageGitlinks(repo *gogit.Repository, root string, names []string) error {
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	changed := false
	for _, e := range idx.Entries {
		if e.Mode != filemode.Submodule || !slices.Contains(names, e.Name) {
			continue
		}
		dir := filepath.Join(root, filepath.FromSlash(e.Name))
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		sub, err := openCheckout(dir)
		if err != nil {
			return fmt.Errorf("open submodule '%s': %w. Restore it with git submodule update --init %s", e.Name, err, e.Name)
		}
		head, err := sub.Head()
		if err != nil {
			return fmt.Errorf("'%s' does not have a commit checked out: %w. Check one out in '%s', then add it again", e.Name, err, e.Name)
		}
		if e.Hash != head.Hash() {
			e.Hash = head.Hash()
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return repo.Storer.SetIndex(idx)
}

// checkAddAttributes covers explicit files (including a forced ignored file)
// and changed files selected by a directory, wildcard, or an implicit -A.
func checkAddAttributes(repo *gogit.Repository, wt *gogit.Worktree, scopes []string, trackedOnly bool) error {
	root := wt.Filesystem.Root()
	filter := newEOLFilter(repo, root)
	status, err := worktreeStatus(wt)
	if err != nil {
		return err
	}
	for _, name := range scopes {
		if err := filter.refuseConversion(name); err != nil {
			return err
		}
	}
	for name, state := range status {
		if state.Worktree == gogit.Unmodified || trackedOnly && state.Worktree == gogit.Untracked {
			continue
		}
		selected := len(scopes) == 0
		for _, scope := range scopes {
			if scope == "." || pathspecItemMatch(scope, name) != psMatchNone {
				selected = true
				break
			}
		}
		if selected {
			if err := filter.refuseConversion(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// stagesAllHere reports whether `commit -a` has to stage tracked changes
// through worktreeStatus and addPath: go-git's own All stages raw bytes and
// cannot stage a submodule.
func stagesAllHere(repo *gogit.Repository, root string) bool {
	if !coreFileMode(repo) || newEOLFilter(repo, root).mayConvert() {
		return true
	}
	links, err := checkedOutGitlinks(repo, root)
	return err != nil || len(links) > 0
}

func ignoredAddPath(wt *gogit.Worktree, name string, directory bool) (bool, error) {
	lookup, err := newIgnoreLookup(wt.Filesystem.Root())
	if err != nil {
		return false, err
	}
	return lookup.ignored(name, directory)
}
