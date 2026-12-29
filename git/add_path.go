package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/filemode"

	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// errInSubmodule refuses a path that belongs to a submodule's own index.
type errInSubmodule struct{ path, sub string }

func (e *errInSubmodule) Error() string {
	return fmt.Sprintf("Pathspec '%s' is in submodule '%s'. Run git add in '%s' and commit there, then git add %s here", e.path, e.sub, e.sub, e.sub)
}

func indexedGitlinks(idx *index.Index) map[string]bool {
	var links map[string]bool
	for _, e := range idx.Entries {
		if e.Mode == filemode.Submodule {
			if links == nil {
				links = make(map[string]bool)
			}
			links[e.Name] = true
		}
	}
	return links
}

func submoduleAncestor(links map[string]bool, name string) error {
	if len(links) != 0 {
		for p := filepath.Dir(strings.TrimSuffix(name, "/")); p != "." && p != "/"; p = filepath.Dir(p) {
			if links[p] {
				return &errInSubmodule{path: name, sub: p}
			}
		}
	}
	return nil
}

// addPath stages path (relative to the repository root, "." for everything) as
// wt.Add does, and records the checked-out commit of every submodule it
// covers. go-git has no notion of adding a gitlink: it takes the submodule's
// directory for a plain one, and stages nothing or fails reading it as a file.
func addPath(repo *gogit.Repository, wt *gogit.Worktree, path string) error {
	root := wt.Filesystem.Root()
	name := filepath.ToSlash(filepath.Clean(path))
	if name != "." && nestedWorktreePath(root, name) {
		if nestedWorktreePath(root, filepath.ToSlash(filepath.Dir(name))) {
			return &errInSubmodule{path: name, sub: nestedParent(root, name)}
		}
		sub, e := openLinkedAt(filepath.Join(root, name), false)
		if e != nil {
			return e
		}
		head, e := sub.Head()
		if e != nil {
			return fmt.Errorf("nested repository %q has no checked out commit: %w", name, e)
		}
		idx, e := repo.Storer.Index()
		if e != nil {
			return e
		}
		for _, entry := range idx.Entries {
			if strings.HasPrefix(entry.Name, name+"/") {
				return fmt.Errorf("nested repository contains indexed path %q", entry.Name)
			}
		}
		idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool { return e.Name == name && e.Stage != 0 })
		upsertIndexEntry(idx, name, head.Hash(), filemode.Submodule, 0)
		idx.Cache = nil
		return repo.Storer.SetIndex(idx)
	}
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
	st, err := repositoryWorktreeStatus(repo, wt)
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

// stageLeaves batches status-selected files. Submodules and unmerged entries
// retain their specialized handling under the same outer index lock.
func stageLeaves(repo *gogit.Repository, wt *gogit.Worktree, names []string, trackedOnly bool) error {
	if len(names) == 0 {
		return nil
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	special := map[string]bool{}
	conflictChildren := map[string][]string{}
	for _, e := range idx.Entries {
		if e.Mode == filemode.Submodule || e.Stage != 0 {
			special[e.Name] = true
		}
		if e.Stage != 0 {
			for p, ok := parentOf(e.Name); ok; p, ok = parentOf(p) {
				conflictChildren[p] = append(conflictChildren[p], e.Name)
			}
		}
	}
	links := indexedGitlinks(idx)
	var other []string
	removed := map[string]bool{}
	for _, name := range names {
		if err := submoduleAncestor(links, name); err != nil {
			return err
		}
		info, err := wt.Filesystem.Lstat(name)
		blocked := errors.Is(err, syscall.ENOTDIR) || err != nil && symlinkedParent(wt.Filesystem.Root(), name) != ""
		if !blocked && (special[name] || (!trackedOnly || info == nil || !info.IsDir()) && nestedWorktreePath(wt.Filesystem.Root(), name)) {
			other = append(other, name)
			continue
		}
		if blocked || info != nil && info.IsDir() {
			removed[name] = true
			continue
		}
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		// An explicit file selects the unmerged descendants it replaces.
		// A descendant pathspec does not select its unmerged ancestor.
		for _, child := range conflictChildren[name] {
			removed[child] = true
		}
		if err := wt.StageFile(idx, name); err != nil {
			return err
		}
	}
	if len(other) < len(names) {
		if len(removed) > 0 {
			idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool { return removed[e.Name] })
		}
		idx.Cache = nil
		if err := repo.Storer.SetIndex(idx); err != nil {
			return err
		}
	}
	for _, name := range other {
		if err := addPath(repo, wt, name); err != nil {
			return err
		}
	}
	return nil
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
	status, err := repositoryWorktreeStatus(repo, wt)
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

func ignoredAddPath(wt *gogit.Worktree, name string, directory bool) (bool, error) {
	lookup, err := newIgnoreLookup(wt.Filesystem.Root())
	if err != nil {
		return false, err
	}
	return lookup.ignored(name, directory)
}

// addExplicitWorktree stages named, tracked regular files from --work-tree.
// Validate every operand before creating blobs or publishing the index.
func addExplicitWorktree(ctx context.Context, dir, cwd, tree, indexPath string, args []string) (result *ExecResult, retErr error) {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	if indexPath != "" {
		storage, ok := repo.Storer.(*filesystem.Storage)
		if !ok {
			return nil, ErrUnsupported
		}
		storage.SetIndexPath(indexPath)
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	if !filepath.IsAbs(tree) {
		tree = filepath.Join(dir, tree)
	}
	// Both names are resolved, so a work tree reached through a symbolic
	// link is walked like the folder itself and operands get the prefix of
	// the folder the command really runs in.
	tree, err = filepath.EvalSymlinks(tree)
	if err != nil {
		return nil, err
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, err
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(result != nil && result.ExitCode == 0, &retErr) }()
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	filter := newStageConversion(ctx, repo, tree, wt.Filesystem.Root())
	defer filter.report(&result)
	type stagedFile struct {
		entry *index.Entry
		data  []byte
		mode  filemode.FileMode
	}
	names, err := explicitAddPaths(tree, cwd, idx, args)
	if err != nil {
		return nil, err
	}
	var files []stagedFile
	removed := map[string]bool{}
	for _, name := range names {
		if nestedWorktreePath(tree, name) || symlinkedParent(tree, name) != "" {
			return nil, ErrUnsupported
		}
		entry, err := idx.Entry(name)
		if err != nil || entry.Stage != 0 || entry.SkipWorktree || entry.AssumeValid || (entry.Mode != filemode.Regular && entry.Mode != filemode.Executable) {
			return nil, ErrUnsupported
		}
		path := filepath.Join(tree, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			removed[name] = true
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, ErrUnsupported
		}
		if err := filter.refuseConversion(name); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		mode := entry.Mode
		if coreFileMode(repo) {
			mode, err = filemode.NewFromOSFileMode(info.Mode())
			if err != nil {
				return nil, err
			}
		}
		data, err = filter.convert(name, data, entry.Hash)
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: " + err.Error() + "\n"}, nil
		}
		files = append(files, stagedFile{entry, data, mode})
	}
	for _, file := range files {
		hash, err := stashBlob(repo, file.data)
		if err != nil {
			return nil, err
		}
		*file.entry = index.Entry{Name: file.entry.Name, Mode: file.mode, Hash: hash}
	}
	idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool { return removed[e.Name] })
	idx.Cache = nil
	return &ExecResult{}, repo.Storer.SetIndex(idx)
}

// Expand directory operands against both the checkout and its index, so
// tracked files removed from the explicit worktree are included as well.
func explicitAddPaths(tree, cwd string, idx *index.Index, args []string) ([]string, error) {
	info, err := os.Stat(tree)
	if err != nil || !info.IsDir() {
		return nil, ErrUnsupported
	}
	prefix, err := filepath.Rel(tree, cwd)
	if err != nil || !filepath.IsLocal(prefix) {
		prefix = ""
	}
	links := indexedGitlinks(idx)
	var names []string
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || !filepath.IsLocal(arg) || filepath.Clean(arg) != arg {
			return nil, ErrUnsupported
		}
		name := filepath.ToSlash(filepath.Join(prefix, arg))
		if err := submoduleAncestor(links, name); err != nil {
			return nil, err
		}
		if nestedWorktreePath(tree, name) || symlinkedParent(tree, name) != "" {
			return nil, ErrUnsupported
		}
		full := filepath.Join(tree, name)
		info, err := os.Lstat(full)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if info != nil && info.IsDir() {
			err = filepath.WalkDir(full, func(path string, e os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if e.IsDir() {
					rel, _ := filepath.Rel(tree, path)
					if nestedWorktreePath(tree, rel) {
						return ErrUnsupported
					}
					if strings.EqualFold(e.Name(), ".git") {
						return ErrUnsupported
					}
					return nil
				}
				rel, err := filepath.Rel(tree, path)
				if err == nil {
					names = append(names, filepath.ToSlash(rel))
				}
				return err
			})
			if err != nil {
				return nil, err
			}
		}
		start := len(names)
		for _, entry := range idx.Entries {
			if name == "." || entry.Name == name || strings.HasPrefix(entry.Name, name+"/") {
				if entry.Stage != 0 {
					return nil, ErrUnsupported
				}
				names = append(names, entry.Name)
			}
		}
		if len(names) == start {
			return nil, ErrUnsupported
		}
	}
	return sortedUnique(names), nil
}

func legacyNestedAdvice(dir string) string {
	repo, err := openRepo(dir)
	if err != nil {
		return ""
	}
	wt, err := repo.Worktree()
	if err != nil {
		return ""
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return ""
	}
	var parents []string
	root := wt.Filesystem.Root()
	for _, e := range idx.Entries {
		if e.Mode == filemode.Submodule {
			continue
		}
		if parent := nestedParent(root, e.Name); parent != "" && parent != e.Name {
			parents = append(parents, parent)
		}
	}
	cwd, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return ""
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return ""
	}
	var out strings.Builder
	for i, name := range sortedUnique(parents) {
		if i == 5 {
			break
		}
		name, err = filepath.Rel(cwd, filepath.Join(root, name))
		if err != nil {
			continue
		}
		if strings.ContainsAny(name, "*?[\\") || strings.HasPrefix(name, ":") {
			name = ":(literal)" + name
		} else if strings.HasPrefix(name, "-") {
			name = "./" + name
		}
		if strings.ContainsAny(name, "\r\n") {
			var encoded strings.Builder
			encoded.WriteString("$'")
			for _, b := range []byte(name) {
				fmt.Fprintf(&encoded, "\\%03o", b)
			}
			encoded.WriteByte(39)
			name = encoded.String()
		} else if strings.ContainsFunc(name, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("./_-", r))
		}) {
			name = "'" + strings.ReplaceAll(name, "'", "'\\''") + "'"
		}
		fmt.Fprintf(&out, "run: git rm -r --cached %s\n", name)
	}
	return out.String()
}
