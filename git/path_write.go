package git

import (
	"context"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"io"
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

type outsideWritePath struct{ path, root string }

func (e *outsideWritePath) Error() string {
	return fmt.Sprintf("%s: '%s' is outside repository at '%s'", e.path, e.path, e.root)
}

func writePathFailure(err error) (*ExecResult, error) {
	var outside *outsideWritePath
	if errors.As(err, &outside) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: " + outside.Error() + "\n"}, nil
	}
	return nil, err
}

func writePath(root, dir, arg string) (string, error) {
	if arg == "" || strings.HasPrefix(arg, ":") {
		return "", ErrUnsupported
	}
	prefix := filepath.ToSlash(relToRepoRoot(root, dir, "."))
	if prefix == "." {
		prefix = ""
	} else {
		prefix += "/"
	}
	name, ok, err := normalizePathspec(root, prefix, filepath.ToSlash(arg))
	if err != nil || !ok {
		return "", &outsideWritePath{arg, root}
	}
	return name, nil
}

func splitExcludePathspec(arg string) (string, bool) {
	for _, magic := range []string{":!", ":^", ":(exclude)"} {
		if value, ok := strings.CutPrefix(arg, magic); ok {
			return value, true
		}
	}
	return arg, false
}

func selectWritePaths(root, dir string, specs []string, known map[string]bool, unmatched bool) ([]string, *ExecResult, error) {
	var names, excludes []string
	positive := false
	for _, arg := range specs {
		pattern, excluded := splitExcludePathspec(arg)
		spec, err := writePath(root, dir, pattern)
		if err != nil {
			res, err := writePathFailure(err)
			return nil, res, err
		}
		if excluded {
			excludes = append(excludes, spec)
			continue
		}
		positive = true
		start := len(names)
		for name := range known {
			if pathspecItemMatch(spec, name) != psMatchNone {
				names = append(names, name)
			}
		}
		if len(names) == start && unmatched {
			return nil, &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git\n", arg)}, nil
		}
	}
	if !positive && len(excludes) > 0 {
		scope, err := writePath(root, dir, ".")
		if err != nil {
			return nil, nil, err
		}
		for name := range known {
			if pathspecItemMatch(scope, name) != psMatchNone {
				names = append(names, name)
			}
		}
	}
	if len(excludes) > 0 {
		names = slices.DeleteFunc(names, func(name string) bool { return statusMatches(excludes, name) })
	}
	return sortedUnique(names), nil, nil
}

func writeSource(repo *gogit.Repository, rev string) (map[string]object.TreeEntry, error) {
	if rev == "HEAD" {
		return headEntries(repo)
	}
	if _, name, ok := SplitRevPath(rev); ok && (strings.HasPrefix(name, "./") || strings.HasPrefix(name, "../")) {
		return nil, ErrUnsupported
	}
	h, err := resolveReadObject(repo, ".", rev)
	if err != nil {
		return nil, err
	}
	tree, notTree, err := peelTreeObject(repo, h)
	if err != nil {
		return nil, err
	}
	if notTree {
		return nil, fmt.Errorf("%q does not name a tree", rev)
	}
	out := map[string]object.TreeEntry{}
	w := object.NewTreeWalker(tree, true, nil)
	defer w.Close()
	for {
		name, e, err := w.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if e.Mode != filemode.Dir {
			out[name] = e
		}
	}
}

func nativeRestore(_ context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var staged, worktree, end bool
	var source string
	var hasSource bool
	var side string
	var paths []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case end || !strings.HasPrefix(arg, "-") || arg == "-":
			paths = append(paths, arg)
		case arg == "--":
			end = true
		case arg == "--staged":
			staged = true
		case arg == "--worktree":
			worktree = true
		case arg == "--quiet" || arg == "-q":
		case arg == "--ours" || arg == "--theirs":
			side = arg
		case strings.HasPrefix(arg, "--source="):
			source, hasSource = strings.TrimPrefix(arg, "--source="), true
		case arg == "--source":
			if i+1 == len(args) {
				return nil, ErrUnsupported
			}
			i++
			source, hasSource = args[i], true
		case !strings.HasPrefix(arg, "--"):
			for j := 1; j < len(arg); j++ {
				switch arg[j] {
				case 'S':
					staged = true
				case 'W':
					worktree = true
				case 'q':
				case 's':
					source, hasSource = arg[j+1:], true
					if source == "" {
						if i+1 == len(args) {
							return nil, ErrUnsupported
						}
						i++
						source = args[i]
					}
					j = len(arg)
				default:
					return nil, ErrUnsupported
				}
			}
		default:
			return nil, ErrUnsupported
		}
	}
	if hasSource && source == "" {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: could not resolve restore source\n"}, nil
	}
	if len(paths) == 0 {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: you must specify path(s) to restore\n"}, nil
	}
	if staged && source == "" {
		source = "HEAD"
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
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
	if side != "" {
		if hasSource || staged {
			return nil, ErrUnsupported
		}
		return checkoutSide(repo, wt, dir, side == "--theirs", append([]string{"--"}, paths...))
	}
	return restorePaths(repo, wt, dir, source, paths, staged, worktree || !staged, false)
}

// restorePaths preflights the entire selection before replacing any files.
func restorePaths(repo *gogit.Repository, wt *gogit.Worktree, dir, rev string, specs []string, staged, worktree, overlay bool) (*ExecResult, error) {
	root := wt.Filesystem.Root()
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	source := map[string]object.TreeEntry{}
	known, unmerged := map[string]bool{}, map[string]bool{}
	if rev != "" {
		if rev == "HEAD" {
			if _, err := repo.Head(); err != nil {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: could not resolve HEAD\n"}, nil
			}
		}
		source, err = writeSource(repo, rev)
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: could not resolve %s\n", rev)}, nil
		}
	}
	for _, e := range idx.Entries {
		if !overlay || rev == "" {
			known[e.Name] = true
		}
		if rev == "" && e.Stage != 0 {
			unmerged[e.Name] = true
		}
		if rev == "" && e.Stage == 0 {
			source[e.Name] = object.TreeEntry{Mode: e.Mode, Hash: e.Hash}
		}
	}
	for name := range source {
		known[name] = true
	}
	names, res, err := selectWritePaths(root, dir, specs, known, true)
	if res != nil || err != nil {
		return res, err
	}
	return applyPathSelection(repo, wt, idx, source, names, unmerged, staged, worktree, nil)
}

func applyPathSelection(repo *gogit.Repository, wt *gogit.Worktree, idx *index.Index, source map[string]object.TreeEntry, names []string, unmerged map[string]bool, staged, worktree bool, beforeWrite func() error) (*ExecResult, error) {
	root := wt.Filesystem.Root()
	rules, err := newPathRules(repo)
	if err != nil {
		return nil, err
	}
	filter := newEOLFilter(repo, root)
	selected := map[string]bool{}
	var writes []string
	for _, name := range names {
		if worktree && nestedWorktreePath(root, name) {
			return nil, fmt.Errorf("path %s belongs to a nested repository", name)
		}
		selected[name] = true
		e, exists := source[name]
		if exists && worktree {
			if err := filter.refuseConversion(name); err != nil {
				return nil, err
			}
		}
		if err := rules.check(name, e.Mode); err != nil {
			return nil, err
		}
		if !worktree {
			continue
		}
		if unmerged[name] && !staged {
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: path '%s' is unmerged\n", name)}, nil
		}
		if symlinkedParent(root, name) != "" {
			return nil, fmt.Errorf("cannot restore %q through a symbolic link", name)
		}
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if exists {
			for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
				if info, err := os.Lstat(filepath.Join(root, parent)); err == nil && !info.IsDir() {
					return nil, fmt.Errorf("cannot restore %q through non-directory %q", name, parent)
				} else if err != nil && !os.IsNotExist(err) {
					return nil, err
				}
			}
			if !e.Mode.IsFile() || info != nil && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				return nil, fmt.Errorf("cannot restore %q over its current file type", name)
			}
			if _, err := repo.BlobObject(e.Hash); err != nil {
				return nil, err
			}
			writes = append(writes, name)
		}
	}
	if name, file := fileAndDirectory(root, writes); name != "" {
		return nil, fmt.Errorf("cannot restore %q: %q is also a file", name, file)
	}
	// Refuse replacing an index file with a directory (or vice versa)
	// when part of that transition falls outside the path selection.
	if staged {
		files := map[string]bool{}
		for _, e := range idx.Entries {
			if !selected[e.Name] {
				files[e.Name] = true
			}
		}
		for _, name := range names {
			if _, exists := source[name]; exists {
				files[name] = true
			}
		}
		for name := range files {
			for parent, _ := parentOf(name); parent != ""; parent, _ = parentOf(parent) {
				if files[parent] {
					return nil, fmt.Errorf("index path %q conflicts with %q", parent, name)
				}
			}
		}
	}
	for _, e := range idx.Entries {
		if selected[e.Name] && (e.SkipWorktree || e.IntentToAdd || worktree && e.Mode == filemode.Submodule) {
			return nil, ErrUnsupported
		}
	}
	// Rewriting the index advances its timestamp. Keep entries from the
	// old index's racy window eligible for a content check until refreshed.
	if oldIndex, err := os.Stat(repoIndexPath(repo, wt)); err == nil {
		for _, e := range idx.Entries {
			if e.Mode.IsFile() && e.ModifiedAt.Unix() >= oldIndex.ModTime().Unix() {
				e.Size = 0
			}
		}
	}
	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return nil, err
		}
	}
	if worktree {
		for _, name := range names {
			if e, ok := source[name]; ok {
				if err := checkoutBlob(repo, root, name, e.Hash, e.Mode); err != nil {
					return nil, err
				}
			} else if info, err := os.Lstat(filepath.Join(root, name)); err == nil && !info.IsDir() {
				if err := removeTracked(root, name); err != nil {
					return nil, err
				}
			}
		}
		written := &index.Index{}
		replaceSelectedIndex(written, source, writes)
		if _, err := newEOLFilter(repo, root).convertEntries(written, writes); err != nil {
			return nil, err
		}
	}
	if staged {
		replaceSelectedIndex(idx, source, names)
	}
	refresh := false
	if worktree {
		for _, e := range idx.Entries {
			want, ok := source[e.Name]
			if !selected[e.Name] || !ok || e.Stage != 0 || e.Hash != want.Hash || e.Mode != want.Mode {
				continue
			}
			if err := refreshIndexStat(filepath.Join(root, e.Name), e); err != nil {
				return nil, err
			}
			refresh = true
		}
	}
	if staged || refresh {
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}
	return &ExecResult{}, nil
}

func replaceSelectedIndex(idx *index.Index, source map[string]object.TreeEntry, names []string) {
	selected := map[string]bool{}
	for _, name := range names {
		selected[name] = true
	}
	kept := idx.Entries[:0]
	for _, e := range idx.Entries {
		if !selected[e.Name] {
			kept = append(kept, e)
		} else if want, ok := source[e.Name]; ok && e.Stage == 0 && e.Hash == want.Hash && e.Mode == want.Mode {
			kept = append(kept, e)
			delete(selected, e.Name)
		}
	}
	for name := range selected {
		if e, ok := source[name]; ok {
			kept = append(kept, &index.Entry{Name: name, Hash: e.Hash, Mode: e.Mode})
		}
	}
	idx.Entries = kept
	idx.Cache = nil
}

func worktreeChanges(repo *gogit.Repository, wt *gogit.Worktree, againstHead bool) (string, error) {
	st, err := worktreeStatus(wt)
	if err != nil {
		return "", err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return "", err
	}
	var head map[string]object.TreeEntry
	if againstHead {
		head, err = headEntries(repo)
		if err != nil {
			return "", err
		}
	}
	lines := map[string]byte{}
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			lines[e.Name] = 'U'
			continue
		}
		y := byte(' ')
		if s := st[e.Name]; s != nil {
			y = statusLetter(s.Worktree)
			if y == 'M' && worktreeTypeChanged(wt.Filesystem.Root(), e) {
				y = 'T'
			}
		}
		h, inHead := head[e.Name]
		switch {
		case againstHead && !inHead && y == 'D':
			// A staged addition that is gone from disk has no net path.
		case againstHead && !inHead:
			lines[e.Name] = 'A'
		case y != ' ' && y != '?':
			lines[e.Name] = y
		case againstHead:
			if x := indexVsHeadLetter(h, inHead, e, true); x != ' ' {
				lines[e.Name] = x
			}
		}
		delete(head, e.Name)
	}
	for name := range head {
		lines[name] = 'D'
	}
	var names []string
	for name := range lines {
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		display := name
		if againstHead {
			display = quotePath(name, false)
		}
		fmt.Fprintf(&b, "%c\t%s\n", lines[name], display)
	}
	return b.String(), nil
}

// A commit-only operation must not accept a tree selector that the
// repository's commit resolver could otherwise interpret as the base rev.
func writeCommitTarget(repo *gogit.Repository, rev string) (*object.Commit, error) {
	name := strings.TrimSuffix(rev, "^{commit}")
	if strings.Contains(name, "^{") || strings.Contains(name, "@{") || strings.Contains(name, ":") {
		return nil, fmt.Errorf("unsupported commit revision %q", rev)
	}
	h, err := resolveLogCommit(repo, name)
	if err != nil {
		return nil, err
	}
	return repo.CommitObject(h)
}

func nativeReset(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	mode := gogit.MixedReset
	var before, paths []string
	var quiet, dash, explicitMixed bool
	var preserve string
	for _, arg := range args {
		switch {
		case dash:
			paths = append(paths, arg)
		case arg == "--":
			dash = true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case arg == "--keep" || arg == "--merge":
			preserve = arg
		case arg == "--mixed":
			mode, explicitMixed = gogit.MixedReset, true
		case arg == "--soft":
			mode = gogit.SoftReset
		case arg == "--hard":
			mode = gogit.HardReset
		case strings.HasPrefix(arg, "-"):
			return nil, ErrUnsupported
		default:
			before = append(before, arg)
		}
	}
	if preserve != "" && (mode != gogit.MixedReset || explicitMixed) {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	if err := rememberCommandTip(repo); err != nil {
		return nil, err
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
	target := "HEAD"
	revision := false
	if len(before) > 0 {
		_, commitErr := writeCommitTarget(repo, before[0])
		if commitErr == nil || before[0] == "HEAD" {
			target, before, revision = before[0], before[1:], true
		} else if mode == gogit.MixedReset && (len(before) > 1 || len(paths) > 0) {
			if _, err := writeSource(repo, before[0]); err == nil {
				target, before, revision = before[0], before[1:], true
			}
		}
		if revision && !dash {
			root := wt.Filesystem.Root()
			if name, err := writePath(root, dir, target); err == nil {
				if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
					return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': both revision and filename; use '--' to separate paths from revisions\n", target)}, nil
				}
			}
		}
		if dash && len(before) > 0 {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: bad revision '%s'\n", before[0])}, nil
		}
		paths = append(before, paths...)
	}
	if len(paths) > 0 && preserve != "" {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Cannot do %s reset with paths.\n", preserve[2:])}, nil
	}
	if len(paths) > 0 && mode != gogit.MixedReset {
		kind := "soft"
		if mode == gogit.HardReset {
			kind = "hard"
		}
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Cannot do %s reset with paths.\n", kind)}, nil
	}
	result := &ExecResult{}
	if len(paths) > 0 {
		source, err := writeSource(repo, target)
		if err != nil {
			return nil, err
		}
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		root := wt.Filesystem.Root()
		known := map[string]bool{}
		for name := range source {
			known[name] = true
		}
		for _, e := range idx.Entries {
			known[e.Name] = true
		}
		names, invalid, err := selectWritePaths(root, dir, paths, known, false)
		if invalid != nil || err != nil {
			return invalid, err
		}
		if !dash && !revision {
			for _, arg := range paths {
				name, err := writePath(root, dir, arg)
				if err != nil {
					return nil, err
				}
				if _, err := os.Lstat(filepath.Join(root, name)); os.IsNotExist(err) {
					return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree\n", arg)}, nil
				}
			}
		}
		if explicitMixed {
			result.Stderr = "warning: --mixed with paths is deprecated; use 'git reset -- <paths>' instead.\n"
		}
		res, err := applyPathSelection(repo, wt, idx, source, names, nil, true, false, nil)
		if err != nil || res.ExitCode != 0 {
			return res, err
		}
	} else {
		old, headErr := repo.Head()
		if target == "HEAD" && errors.Is(headErr, plumbing.ErrReferenceNotFound) {
			if preserve != "" {
				return nil, ErrUnsupported
			}
			if mode != gogit.SoftReset {
				idx, err := repo.Storer.Index()
				if err != nil {
					return nil, err
				}
				idx.Entries, idx.Cache = nil, nil
				if err := repo.Storer.SetIndex(idx); err != nil {
					return nil, err
				}
			}
			return result, nil
		}
		commit, err := writeCommitTarget(repo, target)
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision\n", target)}, nil
		}
		if headErr == nil {
			st, ok := repo.Storer.(*filesystem.Storage)
			if !ok {
				return nil, ErrUnsupported
			}
			release, e := st.LockReference(old.Name(), old.Hash())
			if e != nil {
				return nil, e
			}
			defer release()
		}
		releaseLogs, err := prepareHeadLogs(ctx, repo, dir, "reset: moving to "+target)
		if err != nil {
			return nil, err
		}
		defer releaseLogs()
		var finishOrig func(bool) error
		if headErr == nil {
			finishOrig, err = prepareOrigHead(repo, old.Hash())
			if err != nil {
				return nil, err
			}
			defer finishOrig(false)
		}
		if preserve != "" {
			res, err := resetPreserving(repo, wt, commit, preserve == "--keep")
			if err != nil || res.ExitCode != 0 {
				return res, err
			}
		} else {
			err = resetTo(repo, wt, commit, mode)
		}
		if errors.Is(err, errSoftInMerge) {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: %v\n", err)}, nil
		}
		if res, ok := unsafePathResult(err); ok {
			return res, nil
		}
		if err != nil {
			return nil, err
		}
		if finishOrig != nil {
			if err := finishOrig(true); err != nil {
				return nil, err
			}
		}
		if mode == gogit.HardReset && !quiet {
			first, _, _ := strings.Cut(commit.Message, "\n")
			result.Stdout = fmt.Sprintf("HEAD is now at %s %s\n", shortHash(commit.Hash), first)
		}
	}
	if !quiet && mode == gogit.MixedReset && preserve == "" {
		changes, err := worktreeChanges(repo, wt, false)
		if err != nil {
			return nil, err
		}
		if changes != "" {
			result.Stdout = "Unstaged changes after reset:\n" + changes
		}
	}
	return result, nil
}

func prepareOrigHead(repo *gogit.Repository, hash plumbing.Hash) (func(bool) error, error) {
	store, ok := repo.Storer.(interface {
		PrepareOrigHead(plumbing.Hash) (func(bool) error, error)
	})
	if !ok {
		return nil, fmt.Errorf("repository cannot lock ORIG_HEAD")
	}
	return store.PrepareOrigHead(hash)
}
