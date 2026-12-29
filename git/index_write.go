package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/memory"
)

func nativeWriteTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	if len(args) != 0 {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: git-write-tree: error building trees (unmerged index)\n"}, nil
		}
	}
	h, err := writeIndexTree(repo, idx)
	if err != nil {
		return nil, err
	}
	return &ExecResult{Stdout: h.String() + "\n"}, nil
}

type overlayObjectStorer struct {
	read  storer.EncodedObjectStorer
	write *memory.Storage
}

func (o *overlayObjectStorer) NewEncodedObject() plumbing.EncodedObject {
	return o.write.NewEncodedObject()
}

func (o *overlayObjectStorer) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	return o.write.SetEncodedObject(obj)
}

func (o *overlayObjectStorer) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if obj, err := o.write.EncodedObject(t, h); err == nil {
		return obj, nil
	}
	return o.read.EncodedObject(t, h)
}

func (o *overlayObjectStorer) IterEncodedObjects(t plumbing.ObjectType) (storer.EncodedObjectIter, error) {
	return o.read.IterEncodedObjects(t)
}

func (o *overlayObjectStorer) HasEncodedObject(h plumbing.Hash) error {
	if err := o.write.HasEncodedObject(h); err == nil {
		return nil
	}
	return o.read.HasEncodedObject(h)
}

func (o *overlayObjectStorer) EncodedObjectSize(h plumbing.Hash) (int64, error) {
	if sz, err := o.write.EncodedObjectSize(h); err == nil {
		return sz, nil
	}
	return o.read.EncodedObjectSize(h)
}

func (o *overlayObjectStorer) AddAlternate(remote string) error {
	return o.read.AddAlternate(remote)
}

// repoFilesystemStorage unwraps *filesystem.Storage even while
// bufferedObjectStorer is temporarily attached to repo.Storer.
func repoFilesystemStorage(s storage.Storer) (*filesystem.Storage, bool) {
	if buf, ok := s.(*bufferedObjectStorer); ok {
		return buf.Storage, buf.Storage != nil
	}
	fs, ok := s.(*filesystem.Storage)
	return fs, ok
}

// bufferedObjectStorer stages newly written objects in a temporary folder on
// disk outside .git until a commit passes all refusal checks, so an
// ErrUnsupported commit never leaves orphan blobs/trees in .git/objects/ and
// commit -a over large files does not hold file contents in RAM.
type bufferedObjectStorer struct {
	*filesystem.Storage
	tmpStore *filesystem.Storage
	seen     map[plumbing.Hash]bool
	hashes   []plumbing.Hash
}

func bufferRepoObjects(repo *gogit.Repository) (flush func() error, cleanup func(), err error) {
	fsStore, ok := repoFilesystemStorage(repo.Storer)
	if !ok {
		return func() error { return nil }, func() {}, nil
	}
	tmpDir, err := os.MkdirTemp("", "yoke-commit-objs-*")
	if err != nil {
		return nil, nil, err
	}
	buf := &bufferedObjectStorer{
		Storage:  fsStore,
		tmpStore: filesystem.NewStorage(osfs.New(tmpDir), cache.NewObjectLRUDefault()),
		seen:     map[plumbing.Hash]bool{},
	}
	repo.Storer = buf
	flushed := false
	cleaned := false
	cleanup = func() {
		if cleaned {
			return
		}
		cleaned = true
		repo.Storer = fsStore
		_ = os.RemoveAll(tmpDir)
	}
	flush = func() error {
		if flushed {
			return nil
		}
		flushed = true
		repo.Storer = fsStore
		defer cleanup()
		for _, h := range buf.hashes {
			if err := fsStore.HasEncodedObject(h); err == nil {
				continue
			}
			obj, err := buf.tmpStore.EncodedObject(plumbing.AnyObject, h)
			if err != nil {
				return err
			}
			if _, err := fsStore.SetEncodedObject(obj); err != nil {
				return err
			}
		}
		buf.hashes = nil
		return nil
	}
	return flush, cleanup, nil
}

func (b *bufferedObjectStorer) NewEncodedObject() plumbing.EncodedObject {
	return b.tmpStore.NewEncodedObject()
}

func (b *bufferedObjectStorer) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	h, err := b.tmpStore.SetEncodedObject(obj)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if !b.seen[h] {
		b.seen[h] = true
		b.hashes = append(b.hashes, h)
	}
	return h, nil
}

func (b *bufferedObjectStorer) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if obj, err := b.tmpStore.EncodedObject(t, h); err == nil {
		return obj, nil
	}
	return b.Storage.EncodedObject(t, h)
}

func (b *bufferedObjectStorer) HasEncodedObject(h plumbing.Hash) error {
	if err := b.tmpStore.HasEncodedObject(h); err == nil {
		return nil
	}
	return b.Storage.HasEncodedObject(h)
}

func (b *bufferedObjectStorer) EncodedObjectSize(h plumbing.Hash) (int64, error) {
	if sz, err := b.tmpStore.EncodedObjectSize(h); err == nil {
		return sz, nil
	}
	return b.Storage.EncodedObjectSize(h)
}

var _ storage.Storer = (*bufferedObjectStorer)(nil)

// previewIndexTree builds the index's root tree in an ephemeral in-memory
// overlay without writing any tree objects to repo.Storer on disk.
func previewIndexTree(repo *gogit.Repository, idx *index.Index) (*object.Tree, plumbing.Hash, error) {
	overlay := &overlayObjectStorer{read: repo.Storer, write: memory.NewStorage()}
	h, err := buildIndexTree(repo, overlay, idx)
	if err != nil {
		return nil, plumbing.ZeroHash, err
	}
	tree, err := object.GetTree(overlay, h)
	if err != nil {
		return nil, plumbing.ZeroHash, err
	}
	return tree, h, nil
}

func writeIndexTree(repo *gogit.Repository, idx *index.Index) (plumbing.Hash, error) {
	return buildIndexTree(repo, repo.Storer, idx)
}

func buildIndexTree(repo *gogit.Repository, target storer.EncodedObjectStorer, idx *index.Index) (plumbing.Hash, error) {
	if err := idx.CheckTreePaths(); err != nil {
		return plumbing.ZeroHash, err
	}
	dirs := map[string][]object.TreeEntry{".": nil}
	files := map[string]bool{}
	for _, e := range idx.Entries {
		if e.IntentToAdd {
			continue
		}
		if e.Stage != 0 || files[e.Name] {
			return plumbing.ZeroHash, ErrUnsupported
		}
		if e.Mode != filemode.Submodule {
			if !e.Mode.IsFile() {
				return plumbing.ZeroHash, ErrUnsupported
			}
			if _, err := repo.BlobObject(e.Hash); err != nil {
				return plumbing.ZeroHash, err
			}
		}
		files[e.Name] = true
		dir := path.Dir(e.Name)
		dirs[dir] = append(dirs[dir], object.TreeEntry{Name: path.Base(e.Name), Mode: canonicalEntryMode(e.Mode), Hash: e.Hash})
		for parent := dir; parent != "."; {
			next := path.Dir(parent)
			if _, ok := dirs[next]; !ok {
				dirs[next] = nil
			}
			parent = next
		}
	}
	names := make([]string, 0, len(dirs))
	for dir := range dirs {
		names = append(names, dir)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[j] == "." {
			return names[i] != "."
		}
		return names[i] != "." && len(names[i]) > len(names[j])
	})
	for _, dir := range names {
		entries := dirs[dir]
		sort.Sort(object.TreeEntrySorter(entries))
		obj := target.NewEncodedObject()
		if err := (&object.Tree{Entries: entries}).Encode(obj); err != nil {
			return plumbing.ZeroHash, err
		}
		h, err := target.SetEncodedObject(obj)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if dir == "." {
			return h, nil
		}
		parent := path.Dir(dir)
		dirs[parent] = append(dirs[parent], object.TreeEntry{Name: path.Base(dir), Mode: filemode.Dir, Hash: h})
	}
	return plumbing.ZeroHash, ErrUnsupported
}

func nativeRefreshIndex(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var quiet, refresh, quietRefresh, add, remove, end bool
	var paths []string
	var cacheEntry *index.Entry
	options := args
	if end := slices.Index(args, "--"); end >= 0 {
		options = args[:end]
	}
	if i := slices.Index(options, "--cacheinfo"); i >= 0 {
		fields := args[i+1:]
		if len(fields) == 1 {
			fields = strings.SplitN(fields[0], ",", 3)
		}
		if len(fields) != 3 || !plumbing.IsHash(fields[1]) {
			return nil, ErrUnsupported
		}
		mode, err := filemode.New(fields[0])
		if err != nil || !(mode.IsFile() || mode == filemode.Submodule) {
			return nil, ErrUnsupported
		}
		cacheEntry = &index.Entry{Name: fields[2], Mode: mode, Hash: plumbing.NewHash(fields[1])}
		args = args[:i]
		if len(args) > 0 && !slices.Equal(args, []string{"--add"}) {
			return nil, ErrUnsupported
		}
	}
	var chmod, assume string
	for _, arg := range args {
		switch {
		case end:
			paths = append(paths, arg)
		case arg == "--":
			end = true
		case arg == "--assume-unchanged" || arg == "--no-assume-unchanged":
			assume = arg
		case arg == "--chmod=+x" || arg == "--chmod=-x":
			if len(paths) != 0 || chmod != "" {
				return nil, ErrUnsupported
			}
			chmod = arg[len("--chmod="):]
		case arg == "--add":
			if len(paths) != 0 {
				return nil, ErrUnsupported
			}
			add = true
		case arg == "--remove":
			if len(paths) != 0 {
				return nil, ErrUnsupported
			}
			remove = true
		case arg == "-q":
			quiet = true
		case arg == "--refresh" || arg == "--really-refresh":
			refresh, quietRefresh = true, quiet
		case !strings.HasPrefix(arg, "-"):
			paths = append(paths, arg)
		default:
			return nil, ErrUnsupported
		}
	}
	if refresh && (len(paths) != 0 || add || remove || chmod != "") {
		return nil, ErrUnsupported
	}
	if assume != "" && (refresh || add || remove || chmod != "" || len(paths) == 0) {
		return nil, ErrUnsupported
	}
	if cacheEntry == nil && assume == "" && !refresh && !add && !remove && chmod == "" && len(paths) == 0 {
		return nil, ErrUnsupported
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
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	if cacheEntry != nil {
		name, err := writePath(wt.Filesystem.Root(), dir, cacheEntry.Name)
		if err != nil {
			return writePathFailure(err)
		}
		rules, err := newPathRules(repo)
		if err != nil {
			return nil, err
		}
		if err = rules.check(name, cacheEntry.Mode); err != nil {
			return nil, err
		}
		if r, err := newIndexPathSet(idx).check(name); r != nil || err != nil {
			return r, err
		}
		cacheEntry.Name = name
		if _, err = idx.Entry(name); err != nil && !add {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: %s: cannot add to the index - missing --add option?\nfatal: git update-index: --cacheinfo cannot add %s\n", name, name)}, nil
		}
		idx.Entries = slices.DeleteFunc(idx.Entries, func(e *index.Entry) bool { return e.Name == name })
		*idx.Add(name) = *cacheEntry
		idx.Cache = nil
		return &ExecResult{}, repo.Storer.SetIndex(idx)
	}
	if assume != "" {
		for _, arg := range paths {
			name, err := writePath(wt.Filesystem.Root(), dir, arg)
			if err != nil {
				return writePathFailure(err)
			}
			e, err := idx.Entry(name)
			if err != nil || e.Stage != 0 {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: Unable to mark file %s\n", arg)}, nil
			}
			e.AssumeValid = assume == "--assume-unchanged"
		}
		return &ExecResult{}, repo.Storer.SetIndex(idx)
	}
	if !refresh {
		return updateIndexPaths(ctx, repo, wt, dir, idx, paths, add, remove, chmod)
	}
	st, err := worktreeStatus(wt)
	if err != nil {
		return nil, err
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, err
	}
	core := cfg.Raw.Section("core")
	trustCTime := !strings.EqualFold(core.Option("trustctime"), "false")
	minimal := strings.EqualFold(core.Option("checkStat"), "minimal")
	indexInfo, err := os.Stat(repoIndexPath(repo, wt))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	result := &ExecResult{}
	var messages []string
	seen := map[string]bool{}
	changed := false
	for _, e := range idx.Entries {
		if seen[e.Name] || e.SkipWorktree {
			continue
		}
		seen[e.Name] = true
		switch {
		case e.Stage != 0:
			messages = append(messages, e.Name+": needs merge\n")
			result.ExitCode = 1
		case e.IntentToAdd || st[e.Name] != nil && st[e.Name].Worktree != gogit.Unmodified:
			if !quietRefresh {
				messages = append(messages, e.Name+": needs update\n")
				result.ExitCode = 1
			}
		default:
			if !e.Mode.IsFile() || symlinkedParent(wt.Filesystem.Root(), e.Name) != "" {
				continue
			}
			name := filepath.Join(wt.Filesystem.Root(), e.Name)
			dirty, err := indexStatChanged(name, e, trustCTime, minimal)
			racy := indexInfo != nil && !e.ModifiedAt.Before(indexInfo.ModTime())
			if err == nil && (dirty || racy) && refreshIndexStat(name, e) == nil {
				changed = true
			}
		}
	}
	sort.Strings(messages)
	result.Stdout = strings.Join(messages, "")
	if changed {
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, fmt.Errorf("refresh index: %w", err)
		}
	}
	return result, nil
}

type indexLockedError struct{ path string }

func (e *indexLockedError) Error() string { return e.path + ".lock: File exists" }

func lockWriteIndex(repo *gogit.Repository, wt *gogit.Worktree) (func(bool, *error), error) {
	name := repoIndexPath(repo, wt)
	if name == "" {
		return nil, ErrUnsupported
	}
	if info, err := os.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("index %q is not a regular file", name)
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	storage, ok := repo.Storer.(interface {
		BeginIndexLock() (func(), error)
		IndexWriteError() error
		PublishIndex() error
	})
	if !ok {
		return nil, fmt.Errorf("repository storage cannot lock index")
	}
	release, err := storage.BeginIndexLock()
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, &indexLockedError{name}
		}
		return nil, fmt.Errorf("cannot lock index: %w", err)
	}
	return func(success bool, cmdErr *error) {
		if cause := storage.IndexWriteError(); cause != nil && !errors.Is(*cmdErr, cause) {
			*cmdErr = cause
		}
		if success && *cmdErr == nil {
			*cmdErr = storage.PublishIndex()
		}
		release()
	}, nil
}

// withLockedIndexBatch stages legacy API operations that acquire their own index lock.
func withLockedIndexBatch(r *gogit.Repository, w *gogit.Worktree, stage func() error) (err error) {
	unlock, err := lockWriteIndex(r, w)
	if err != nil {
		return err
	}
	defer func() { unlock(err == nil, &err) }()
	storage, ok := r.Storer.(interface{ WithIndexBatch(func() error) error })
	if !ok {
		return ErrUnsupported
	}
	return storage.WithIndexBatch(stage)
}

func unmergedNames(repo *gogit.Repository) ([]string, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range idx.Entries {
		if e.Stage != 0 {
			names = append(names, e.Name)
		}
	}
	return sortedUnique(names), nil
}

// update-index requires --replace for either direction of a D/F collision.
type indexPathSet struct {
	entries map[string]*index.Entry
	dirs    map[string]bool
	links   map[string]bool
}

func newIndexPathSet(idx *index.Index) indexPathSet {
	s := indexPathSet{make(map[string]*index.Entry, len(idx.Entries)), map[string]bool{}, indexedGitlinks(idx)}
	for _, e := range idx.Entries {
		s.entries[e.Name] = e
		for p := path.Dir(e.Name); p != "." && !s.dirs[p]; p = path.Dir(p) {
			s.dirs[p] = true
		}
	}
	return s
}

func (s indexPathSet) check(name string) (*ExecResult, error) {
	if err := submoduleAncestor(s.links, name); err != nil {
		return nil, err
	}
	conflict := s.dirs[name]
	for p := path.Dir(name); p != "." && !conflict; p = path.Dir(p) {
		conflict = s.entries[p] != nil
	}
	if conflict {
		return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: '%s' appears as both a file and as a directory\nfatal: cannot add %s to the index\n", name, name)}, nil
	}
	return nil, nil
}

func updateIndexPaths(ctx context.Context, repo *gogit.Repository, wt *gogit.Worktree, dir string, idx *index.Index, paths []string, add, remove bool, chmod string) (*ExecResult, error) {
	root := wt.Filesystem.Root()
	var stage, drop []string
	pathsInIndex := newIndexPathSet(idx)
	for _, arg := range paths {
		name, err := writePath(root, dir, arg)
		if err != nil {
			return writePathFailure(err)
		}
		if name == "" || strings.HasSuffix(name, "/") || symlinkedParent(root, name) != "" {
			return nil, ErrUnsupported
		}
		if r, err := pathsInIndex.check(name); r != nil || err != nil {
			return r, err
		}
		entry := pathsInIndex.entries[name]
		if entry != nil && (entry.Stage != 0 || entry.SkipWorktree || entry.IntentToAdd || !entry.Mode.IsFile()) {
			return nil, ErrUnsupported
		}
		info, err := os.Lstat(filepath.Join(root, name))
		switch {
		case os.IsNotExist(err):
			if entry != nil && remove {
				drop = append(drop, name)
			} else if !remove {
				return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: %s: does not exist\n", arg)}, nil
			}
		case err != nil:
			return nil, err
		case chmod != "" && (!info.Mode().IsRegular() || entry != nil && entry.Mode == filemode.Symlink && linksDisabled(repo)):
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: git update-index: cannot chmod %s '%s'\n", chmod, arg)}, nil
		case !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0:
			return nil, ErrUnsupported
		case entry == nil && !add:
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: %s: cannot add to the index without --add\n", arg)}, nil
		default:
			stage = append(stage, name)
		}
	}

	filter := newStageConversion(ctx, repo, root, root)
	for _, name := range stage {
		if err := filter.refuseConversion(name); err != nil {
			return nil, err
		}
	}
	before, modes := indexSnapshot(repo), indexModes(repo)
	if err := stageLeaves(repo, wt, stage, false); err != nil {
		return nil, err
	}
	if len(drop) > 0 {
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		replaceSelectedIndex(idx, nil, drop)
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}
	if err := filter.finishAdd(before, modes); err != nil {
		return nil, err
	}
	if chmod != "" && len(stage) > 0 {
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		mode := filemode.Regular
		if chmod == "+x" {
			mode = filemode.Executable
		}
		for _, name := range stage {
			entry, err := idx.Entry(name)
			if err != nil {
				return nil, err
			}
			if entry.Mode != filemode.Symlink {
				entry.Mode = mode
			}
		}
		idx.Cache = nil
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}

	return &ExecResult{Stderr: filter.warnings.String()}, nil
}
