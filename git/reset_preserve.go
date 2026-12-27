package git

import (
	"fmt"
	"os"
	"path/filepath"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func resetPreserving(repo *gogit.Repository, wt *gogit.Worktree, target *object.Commit, keep bool) (*ExecResult, error) {
	root := wt.Filesystem.Root()
	if keep && mergeInProgress(root) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: Cannot do a keep reset in the middle of a merge.\n"}, nil
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	indexed := map[string]*index.Entry{}
	names := map[string]bool{}
	for _, e := range idx.Entries {
		if e.Stage != 0 || e.SkipWorktree || e.IntentToAdd || !e.Mode.IsFile() {
			return nil, ErrUnsupported
		}
		indexed[e.Name], names[e.Name] = e, true
	}
	source, err := writeSource(repo, target.Hash.String())
	if err != nil {
		return nil, err
	}
	base, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	head, err := repo.Head()
	if err != nil {
		return nil, err
	}
	var all, writes []string
	for _, tree := range []map[string]object.TreeEntry{source, base} {
		for name, e := range tree {
			if !e.Mode.IsFile() {
				return nil, ErrUnsupported
			}
			names[name] = true
		}
	}
	scan, err := newDiffStatScan(repo)
	if err != nil {
		return nil, err
	}
	filter := newEOLFilter(repo, root)
	var uncertainWrite string
	for name := range names {
		all = append(all, name)
		want, before := source[name], base[name]
		entry := indexed[name]
		var staged object.TreeEntry
		if entry != nil {
			staged = object.TreeEntry{Mode: canonicalEntryMode(entry.Mode), Hash: entry.Hash}
		}
		want.Mode, before.Mode = canonicalEntryMode(want.Mode), canonicalEntryMode(before.Mode)
		if keep && want.Hash == before.Hash && want.Mode == before.Mode {
			continue
		}
		full := filepath.Join(root, name)
		if want.Hash == staged.Hash && want.Mode == staged.Mode {
			if keep && entry == nil {
				if _, err := os.Lstat(full); !os.IsNotExist(err) {
					return nil, ErrUnsupported
				}
			}
			continue
		}
		if staged.Mode == filemode.Symlink || want.Mode == filemode.Symlink {
			return nil, fmt.Errorf("%w: preserving reset would replace or remove a symbolic link at %q", ErrUnsupported, name)
		}
		if symlinkedParent(root, name) != "" {
			return nil, ErrUnsupported
		}
		info, statErr := os.Lstat(full)
		if statErr != nil && !os.IsNotExist(statErr) {
			return nil, statErr
		}
		dirty := false
		if entry != nil && statErr == nil {
			_, dirty, err = scan.check(entry)
			if err != nil {
				return nil, err
			}
			if !dirty && info.Mode().IsRegular() {
				// A matching stat entry can hide a same-size edit.
				data, err := os.ReadFile(full)
				if err != nil {
					return nil, err
				}
				dirty = plumbing.ComputeHash(plumbing.BlobObject, filter.toGit(name, data, entry.Hash)) != entry.Hash
				if dirty {
					return nil, fmt.Errorf("%w: reset would overwrite content at %q despite matching stat information", ErrUnsupported, name)
				}
			}
			if dirty && (scan.status[name] == nil || scan.status[name].Worktree == gogit.Unmodified) {
				// Stat-only differences on the same file depend on the
				// timestamps recorded by the index writer and by Git's build.
				current := *entry
				if err := refreshIndexStat(full, &current); err != nil || current.Inode == entry.Inode || entry.Inode == 0 {
					return nil, fmt.Errorf("%w: cannot verify reset stat information at %q", ErrUnsupported, name)
				}
			}
		}
		stagedChange := staged.Hash != before.Hash || staged.Mode != before.Mode
		if keep && stagedChange || dirty {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: Entry '%s' not uptodate. Cannot merge.\nfatal: Could not reset index file.\n", name)}, nil
		}
		// A refreshed index can hide a worktree rewrite that retained the
		// same content. Replacing an existing path in merge mode relies
		// on knowing whether its stat information predates such a rewrite.
		if !keep && (stagedChange || target.Hash != head.Hash() && statErr == nil) && (uncertainWrite == "" || name < uncertainWrite) {
			uncertainWrite = name
		}
		if entry == nil && statErr == nil {
			return nil, fmt.Errorf("%w: untracked path %q obstructs reset", ErrUnsupported, name)
		}
		writes = append(writes, name)
	}
	if uncertainWrite != "" {
		return nil, fmt.Errorf("%w: reset --merge cannot verify replacing %q", ErrUnsupported, uncertainWrite)
	}
	res, err := applyPathSelection(repo, wt, idx, source, sortedUnique(writes), nil, false, true, nil)
	if err != nil || res.ExitCode != 0 {
		return res, err
	}
	replaceSelectedIndex(idx, source, all)
	if err := repo.Storer.SetIndex(idx); err != nil {
		return nil, err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(head.Name(), target.Hash)); err != nil {
		return nil, err
	}
	endOperation(root)
	return res, nil
}

// abortMerge restores paths recorded by the merge while preserving unrelated
// edits. Autostash requires replay after the reset, so refuse it up front.
func abortMerge(dir string) (outcome *ExecResult, returnErr error) {
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	root := wt.Filesystem.Root()
	if !mergeInProgress(root) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: There is no merge to abort (MERGE_HEAD missing).\n"}, nil
	}
	admin, err := resolveGitDir(root)
	if err != nil {
		return nil, err
	}
	if _, err := os.Lstat(filepath.Join(admin, "MERGE_AUTOSTASH")); !os.IsNotExist(err) {
		return nil, ErrUnsupported
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	source, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	scan, err := newDiffStatScan(repo)
	if err != nil {
		return nil, err
	}
	var writes []string
	indexed := map[string]bool{}
	for _, e := range idx.Entries {
		indexed[e.Name] = true
		want := source[e.Name]
		if e.Stage != 0 {
			writes = append(writes, e.Name)
			continue
		}
		if want.Hash == e.Hash && canonicalEntryMode(want.Mode) == canonicalEntryMode(e.Mode) {
			continue
		}
		if e.SkipWorktree || e.IntentToAdd || e.Mode == filemode.Submodule {
			return nil, ErrUnsupported
		}
		_, dirty, err := scan.check(e)
		if err != nil {
			return nil, err
		}
		if dirty {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: Entry '%s' not uptodate. Cannot merge.\n", e.Name)}, nil
		}
		writes = append(writes, e.Name)
	}
	for name := range source {
		if !indexed[name] {
			if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
				return nil, ErrUnsupported
			}
			writes = append(writes, name)
		}
	}
	res, err := applyPathSelection(repo, wt, idx, source, sortedUnique(writes), nil, true, true, nil)
	if err == nil && res.ExitCode == 0 {
		endOperation(root)
	}
	return res, err
}
