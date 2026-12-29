package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const stashRef = plumbing.ReferenceName("refs/stash")

func stashPush(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var message string
	var quiet, end, keepIndex, includeUntracked, includeIgnored, stagedOnly bool
	var specs []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case end || !strings.HasPrefix(arg, "-"):
			specs = append(specs, arg)
		case arg == "--":
			end = true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case arg == "-k" || arg == "--keep-index":
			keepIndex = true
		case arg == "-a" || arg == "--all":
			includeUntracked, includeIgnored = true, true
		case arg == "-S" || arg == "--staged":
			stagedOnly = true
		case arg == "-u" || arg == "--include-untracked":
			includeUntracked = true
		case arg == "-qm" || arg == "-m" || arg == "--message":
			quiet = quiet || arg == "-qm"
			if i+1 == len(args) {
				return nil, ErrUnsupported
			}
			i++
			message = args[i]
		case strings.HasPrefix(arg, "--message="):
			message = strings.TrimPrefix(arg, "--message=")
		case strings.HasPrefix(arg, "-m"):
			message = arg[2:]
		default:
			return nil, ErrUnsupported
		}
	}
	if len(specs) != 0 && (keepIndex || includeUntracked || stagedOnly) || stagedOnly && (includeUntracked || keepIndex) {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
	}
	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()
	root := wt.Filesystem.Root()
	_, common, err := mainGitDir(root)
	if err != nil {
		return nil, err
	}
	headRef, err := repo.Head()
	if err != nil {
		return &ExecResult{ExitCode: 1, Stderr: "You do not have the initial commit yet\n"}, nil
	}
	// Keep the source checkout stable until its changes have been saved and reset.
	guardRepo, e := openRepo(dir)
	if e != nil {
		return nil, e
	}
	guard, ok := guardRepo.Storer.(*filesystem.Storage)
	if !ok {
		return nil, ErrUnsupported
	}
	if e := rememberCommandTip(guardRepo); e != nil {
		return nil, e
	}
	releaseTip, e := guard.LockReference(headRef.Name(), headRef.Hash())
	if e != nil {
		return nil, e
	}
	defer releaseTip()
	head, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return nil, err
	}
	base, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	status, err := worktreeStatus(wt)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	inIndex := map[string]*index.Entry{}
	indexed := map[string]bool{}
	for name := range base {
		known[name] = true
	}
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			return &ExecResult{ExitCode: 1, Stdout: fmt.Sprintf("%s: needs merge\n", e.Name)}, nil
		}
		if e.IntentToAdd {
			return nil, ErrUnsupported
		}
		known[e.Name], indexed[e.Name], inIndex[e.Name] = true, true, e
	}
	var names []string
	if len(specs) == 0 {
		for name := range known {
			names = append(names, name)
		}
		sort.Strings(names)
	} else {
		var res *ExecResult
		// Git validates an explicit selection against the index, then
		// includes staged deletions within paths that did match it.
		if _, res, err := selectWritePaths(root, dir, specs, indexed, true); res != nil || err != nil {
			if res != nil && res.ExitCode == 1 {
				res.Stderr += "Did you forget to 'git add'?\n"
			}
			return res, err
		}
		names, res, err = selectWritePaths(root, dir, specs, known, false)
		if res != nil || err != nil {
			return res, err
		}
	}
	filter := newStageConversion(ctx, repo, root, root)
	defer filter.report(&outcome)
	for name, state := range status {
		selected := len(specs) == 0 || slices.Contains(names, name)
		if selected && (includeUntracked || indexed[name]) && state.Worktree != gogit.Unmodified {
			if err := filter.refuseConversion(name); err != nil {
				return nil, err
			}
		}
	}
	var changed []string
	snapshot := &index.Index{Entries: append([]*index.Entry(nil), idx.Entries...)}
	updates := map[string]object.TreeEntry{}
	for _, name := range names {
		if nestedWorktreePath(root, name) && (inIndex[name] == nil || inIndex[name].Mode != filemode.Submodule) {
			return nil, ErrUnsupported
		}
		e := inIndex[name]
		b, ok := base[name]
		x := indexVsHeadLetter(b, ok, e, e != nil)
		if e != nil && e.SkipWorktree {
			if x != ' ' {
				return nil, ErrUnsupported
			}
			continue
		}
		s := status[name]
		if stagedOnly {
			if x == ' ' {
				continue
			}
			if s != nil && s.Worktree != gogit.Unmodified || e != nil && e.Mode == filemode.Submodule {
				return nil, ErrUnsupported
			}
		}
		if e == nil && ok {
			if _, err := os.Lstat(filepath.Join(root, name)); !os.IsNotExist(err) {
				return nil, fmt.Errorf("%w: stash of a staged deletion with a worktree replacement at %q", ErrUnsupported, name)
			}
		}
		if e == nil || s == nil || s.Worktree == gogit.Unmodified {
			if x != ' ' {
				changed = append(changed, name)
				if e != nil {
					updates[name] = object.TreeEntry{Hash: e.Hash, Mode: e.Mode}
				}
			}
			continue
		}
		// Stash ignores submodule worktree dirt.
		if e.Mode == filemode.Submodule {
			if x != ' ' {
				return nil, ErrUnsupported
			}
			continue
		}
		changed = append(changed, name)
		if symlinkedParent(root, name) != "" {
			return nil, ErrUnsupported
		}
		full := filepath.Join(root, name)
		info, err := os.Lstat(full)
		if os.IsNotExist(err) || err == nil && info.IsDir() {
			if !ok {
				// A staged addition missing from both HEAD and disk is
				// absent from the worktree delta on top of the index.
				updates[name] = object.TreeEntry{Hash: e.Hash, Mode: e.Mode}
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		var data []byte
		mode := filemode.Regular
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, readErr := os.Readlink(full)
			data, mode, err = []byte(filepath.ToSlash(link)), filemode.Symlink, readErr
		case info.Mode().IsRegular():
			data, err = os.ReadFile(full)
			if e.Mode == filemode.Symlink && linksDisabled(repo) {
				mode = filemode.Symlink
			} else {
				if err == nil {
					data, err = filter.convert(name, data, e.Hash)
				}
			}
			if mode != filemode.Symlink && (coreFileMode(repo) && info.Mode().Perm()&0o100 != 0 || !coreFileMode(repo) && e.Mode == filemode.Executable) {
				mode = filemode.Executable
			}
		default:
			return nil, ErrUnsupported
		}
		if err != nil {
			return nil, err
		}
		h, err := stashBlob(repo, data)
		if err != nil {
			return nil, err
		}
		updates[name] = object.TreeEntry{Hash: h, Mode: mode}
	}
	var untracked []string
	untrackedIndex := &index.Index{}
	if includeUntracked {
		var paths []string
		for name, state := range status {
			if state.Worktree == gogit.Untracked && state.Staging == gogit.Untracked {
				if !nestedWorktreePath(root, name) {
					paths = append(paths, name)
				}
			}
		}
		if includeIgnored {
			ignored, err := ignoredFiles(root, &porcelainState{idx: idx, untracked: paths})
			if err != nil {
				return nil, err
			}
			for _, name := range ignored {
				if err := filter.refuseConversion(name); err != nil {
					return nil, err
				}
			}
			paths = append(paths, ignored...)
		}
		for _, name := range paths {
			if symlinkedParent(root, name) != "" {
				return nil, ErrUnsupported
			}
			full := filepath.Join(root, name)
			info, err := os.Lstat(full)
			if err != nil {
				return nil, err
			}
			var data []byte
			mode := filemode.Regular
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				link, readErr := os.Readlink(full)
				data, mode, err = []byte(filepath.ToSlash(link)), filemode.Symlink, readErr
			case info.Mode().IsRegular():
				data, err = os.ReadFile(full)
				if err == nil {
					data, err = filter.convert(name, data, plumbing.ZeroHash)
				}
				if coreFileMode(repo) && info.Mode().Perm()&0o100 != 0 {
					mode = filemode.Executable
				}
			default:
				return nil, ErrUnsupported
			}
			if err != nil {
				return nil, err
			}
			h, err := stashBlob(repo, data)
			if err != nil {
				return nil, err
			}
			untracked = append(untracked, name)
			untrackedIndex.Entries = append(untrackedIndex.Entries, &index.Entry{Name: name, Hash: h, Mode: mode})
		}
		sort.Strings(untracked)
	}
	if len(changed) == 0 && len(untracked) == 0 {
		if quiet {
			return &ExecResult{}, nil
		}
		return &ExecResult{Stdout: "No local changes to save\n"}, nil
	}
	replaceSelectedIndex(snapshot, updates, changed)
	branch := "(no branch)"
	if headRef.Name().IsBranch() {
		branch = headRef.Name().Short()
	}
	subject, _, _ := strings.Cut(head.Message, "\n")
	description := shortHash(head.Hash) + " " + subject
	label := "WIP on " + branch + ": " + description
	if message != "" {
		label = "On " + branch + ": " + message
	}
	a, c, err := commitIdentities(ctx, repo)
	if err != nil {
		return nil, err
	}
	records, err := readStashLog(repo, common)
	if err != nil {
		return nil, err
	}
	recordReset := func() error { return nil }
	if len(specs) == 0 && !stagedOnly {
		admin, err := resolveGitDir(root)
		if err != nil {
			return nil, err
		}
		var release func() error
		recordReset, release, err = lockRefLog(ctx, repo, admin, plumbing.HEAD, head.Hash, head.Hash, "reset: moving to HEAD")
		if err != nil {
			return nil, err
		}
		defer release()
	}

	save := func() error {
		indexCommit, err := stashCommit(repo, idx, *a, *c, "index on "+branch+": "+description+"\n", head.Hash)
		if err != nil {
			return err
		}
		parents := []plumbing.Hash{head.Hash, indexCommit}
		if includeUntracked {
			u, err := stashCommit(repo, untrackedIndex, *a, *c, "untracked files on "+branch+": "+description+"\n")
			if err != nil {
				return err
			}
			parents = append(parents, u)
		}
		h, err := stashCommit(repo, snapshot, *a, *c, label, parents...)
		if err != nil {
			return err
		}
		if len(records) > 0 && records[len(records)-1].hash == h {
			return nil // updating refs/stash to its current id adds no reflog entry
		}
		var identity strings.Builder
		if err := c.Encode(&identity); err != nil {
			return err
		}
		return writeStashLog(repo, common, records, append(records, stashRecord{h, identity.String(), strings.ReplaceAll(label, "\n", " ")}))
	}
	// A full push uses the same tracked-file selection as a scoped push.
	// Save both snapshots before discarding paths from either layer.
	// Git's keep-index checkout is skipped when the saved index is empty.
	keepIndex = keepIndex && len(idx.Entries) > 0
	if keepIndex {
		base = map[string]object.TreeEntry{}
		for _, e := range idx.Entries {
			base[e.Name] = object.TreeEntry{Hash: e.Hash, Mode: e.Mode}
		}
	}
	res, err := applyPathSelection(repo, wt, idx, base, append(changed, untracked...), nil, !keepIndex, true, save)
	if err != nil || res.ExitCode != 0 {
		return res, err
	}
	if err := recordReset(); err != nil {
		return nil, err
	}
	if !quiet {
		res.Stdout = "Saved working directory and index state " + label + "\n"
	}
	if len(specs) != 0 && !slices.ContainsFunc(changed, func(name string) bool {
		want, old := updates[name], base[name]
		return want.Hash != old.Hash || canonicalEntryMode(want.Mode) != canonicalEntryMode(old.Mode)
	}) {
		res.ExitCode = 1
		res.Stderr = "error: No valid patches in input (allow with \"--allow-empty\")\n"
	}
	return res, nil
}

func stashBlob(repo *gogit.Repository, data []byte) (plumbing.Hash, error) {
	obj := repo.Storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	obj.SetSize(int64(len(data)))
	w, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	_, err = w.Write(data)
	if err := errors.Join(err, w.Close()); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(obj)
}

func stashCommit(repo *gogit.Repository, idx *index.Index, a, c object.Signature, msg string, parents ...plumbing.Hash) (plumbing.Hash, error) {
	tree, err := writeIndexTree(repo, idx)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	obj := repo.Storer.NewEncodedObject()
	commit := object.Commit{Author: a, Committer: c, Message: msg, TreeHash: tree, ParentHashes: parents}
	if err := commit.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(obj)
}

type stashRecord struct {
	hash         plumbing.Hash
	who, message string
}

func readStashLog(repo *gogit.Repository, common string) ([]stashRecord, error) {
	data, err := os.ReadFile(filepath.Join(common, "logs", "refs", "stash"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	var records []stashRecord
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line == "" {
			continue
		}
		_, rest, _ := strings.Cut(line, " ")
		hash, rest, _ := strings.Cut(rest, " ")
		who, msg, ok := strings.Cut(rest, "\t")
		if len(hash) != 40 || !ok {
			return nil, fmt.Errorf("invalid stash reflog")
		}
		records = append(records, stashRecord{plumbing.NewHash(hash), who, msg})
	}
	ref, err := repo.Reference(stashRef, false)
	if errors.Is(err, plumbing.ErrReferenceNotFound) && len(records) == 0 {
		return records, nil
	}
	if err != nil || len(records) == 0 || records[len(records)-1].hash != ref.Hash() {
		return nil, fmt.Errorf("stash ref and reflog disagree")
	}
	return records, nil
}

func writeStashLog(repo *gogit.Repository, common string, prior, records []stashRecord) error {
	file := filepath.Join(common, "logs", "refs", "stash")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	lock := file + ".lock"
	f, releaseFile, err := filesystem.CreateOwnedFile(lock, 0o644)
	if err != nil {
		return err
	}
	defer releaseFile()

	current, err := readStashLog(repo, common)
	if err != nil || !slices.Equal(prior, current) {
		f.Close()
		return fmt.Errorf("stash stack changed while preparing the operation")
	}
	var old plumbing.Hash
	for _, r := range records {
		if _, err := fmt.Fprintf(f, "%s %s %s\t%s\n", old, r.hash, r.who, r.message); err != nil {
			f.Close()
			return err
		}
		old = r.hash
	}
	if err := f.Close(); err != nil {
		return err
	}
	if len(records) == 0 {
		if err := repo.Storer.RemoveReference(stashRef); err != nil {
			return err
		}
		return os.Remove(file)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(stashRef, old)); err != nil {
		return err
	}
	return os.Rename(lock, file)
}

// Pop the conflict-free cases of the ordinary stash format. Keep the stash
// when the current checkout needs a merge or would overwrite local work.
func applyStashCommit(repo *gogit.Repository, dir, common string, records []stashRecord, n int, label string, pop, quiet bool) (outcome *ExecResult, returnErr error) {
	pos := len(records) - 1 - n
	record := records[pos]
	c, err := repo.CommitObject(record.hash)
	if err != nil || len(c.ParentHashes) < 2 || len(c.ParentHashes) > 3 {
		return nil, ErrUnsupported
	}
	head, err := repo.Head()
	if err != nil || head.Hash() != c.ParentHashes[0] {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, err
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
	base, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	target, err := writeSource(repo, record.hash.String())
	if err != nil {
		return nil, err
	}
	st, err := worktreeStatus(wt)
	if err != nil {
		return nil, err
	}
	if !quiet {
		ps, err := loadPorcelainState(repo, wt)
		if err != nil || ps.unsupported != "" || !head.Name().IsBranch() {
			return nil, ErrUnsupported
		}
	}
	for _, e := range idx.Entries {
		if e.Stage != 0 || e.IntentToAdd || e.SkipWorktree {
			return nil, ErrUnsupported
		}
	}
	var names []string
	for name, e := range base {
		if t, ok := target[name]; !ok || t.Mode != e.Mode || t.Hash != e.Hash {
			names = append(names, name)
		}
	}
	for name := range target {
		if _, ok := base[name]; !ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var writes []string
	for _, name := range names {
		want, exists := target[name]
		if e, err := idx.Entry(name); exists && err == nil && e.Hash == want.Hash && e.Mode == want.Mode {
			if state := st[name]; state == nil || state.Worktree == gogit.Unmodified {
				continue
			}
		}
		if status := st[name]; status != nil && (status.Staging != gogit.Unmodified || status.Worktree != gogit.Unmodified) {
			if status.Staging == gogit.Unmodified && status.Worktree == gogit.Deleted && !exists {
				if _, err := os.Lstat(filepath.Join(wt.Filesystem.Root(), name)); os.IsNotExist(err) {
					continue // the worktree already has the stashed deletion
				}
			}
			if status.Staging != gogit.Unmodified || status.Worktree != gogit.Modified || !exists {
				return nil, fmt.Errorf("%w: stash merge overlaps local changes at %q", ErrUnsupported, name)
			}
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: local changes to '%s' would be overwritten by merge\n", name)}, nil
		}
		if _, ok := base[name]; !ok {
			if _, err := os.Lstat(filepath.Join(wt.Filesystem.Root(), name)); !os.IsNotExist(err) {
				return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: untracked path '%s' would be overwritten by merge\n", name)}, nil
			}
		}
		writes = append(writes, name)
	}
	// Git stages paths added by the tracked snapshot even without --index.
	var added []string
	for _, name := range writes {
		if _, ok := base[name]; !ok {
			added = append(added, name)
		}
	}
	if len(c.ParentHashes) == 3 {
		untracked, err := writeSource(repo, c.ParentHashes[2].String())
		if err != nil {
			return nil, err
		}
		for name, entry := range untracked {
			if _, ok := target[name]; ok || symlinkedParent(wt.Filesystem.Root(), name) != "" {
				return nil, ErrUnsupported
			}
			if _, err := idx.Entry(name); err == nil {
				return nil, fmt.Errorf("%w: stash untracked path %q is already in the index", ErrUnsupported, name)
			}
			if _, err := os.Lstat(filepath.Join(wt.Filesystem.Root(), name)); !os.IsNotExist(err) {
				return nil, fmt.Errorf("%w: stash untracked path %q already exists", ErrUnsupported, name)
			}
			target[name] = entry
			writes = append(writes, name)
		}
		sort.Strings(writes)
	}
	res, err := applyPathSelection(repo, wt, idx, target, writes, nil, false, true, nil)
	if err != nil || res.ExitCode != 0 {
		return res, err
	}
	if len(added) > 0 {
		replaceSelectedIndex(idx, target, added)
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}
	result := &ExecResult{}
	if !quiet {
		status, err := commitNoChanges(repo, wt, dir)
		if err != nil {
			return nil, err
		}
		result.Stdout = status.Stdout
	}
	if pop {
		dropped, err := dropStashCommit(repo, common, records, n, label, quiet)
		if err != nil {
			return nil, err
		}
		result.Stdout += dropped.Stdout
	}
	return result, nil
}

func dropStashCommit(repo *gogit.Repository, common string, records []stashRecord, n int, label string, quiet bool) (*ExecResult, error) {
	pos := len(records) - 1 - n
	if err := writeStashLog(repo, common, records, slices.Delete(slices.Clone(records), pos, pos+1)); err != nil {
		return nil, err
	}
	if quiet {
		return &ExecResult{}, nil
	}
	return &ExecResult{Stdout: fmt.Sprintf("Dropped %s (%s)\n", label, records[pos].hash)}, nil
}

func showStashCommit(repo *gogit.Repository, hash plumbing.Hash, mode string) (*ExecResult, error) {
	stash, err := repo.CommitObject(hash)
	if err != nil || len(stash.ParentHashes) < 2 {
		return nil, ErrUnsupported
	}
	parent, err := stash.Parent(0)
	if err != nil {
		return nil, err
	}
	base, err := parent.Tree()
	if err != nil {
		return nil, err
	}
	target, err := stash.Tree()
	if err != nil {
		return nil, err
	}
	var out string
	if mode == "patch" {
		wt, err := repo.Worktree()
		if err != nil {
			return nil, err
		}
		indent, err := diffIndentHeuristic(repo)
		if err != nil {
			return nil, err
		}
		abbr, err := newAbbreviator(repo)
		if err != nil {
			return nil, err
		}
		out, err = treePatch(wt.Filesystem.Root(), base, target, nil, false, indent, abbr)
		if err != nil {
			return nil, err
		}
	} else {
		out, err = historySummary(repo, base, target, nil, mode)
		if err != nil {
			return nil, err
		}
	}
	return &ExecResult{Stdout: out}, nil
}
