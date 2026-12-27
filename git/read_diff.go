package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
)

type readDiffOptions struct {
	nameOnly, nameStatus, quiet, exitCode, nul, cached, recursive, noCommit, root bool
	revs, paths                                                                   []string
}

func parseReadDiff(verb string, args []string) (readDiffOptions, error) {
	var opt readDiffOptions
	for i, arg := range args {
		switch {
		case arg == "--":
			opt.paths = append(opt.paths, args[i+1:]...)
			return opt, nil
		case arg == "--exit-code":
			opt.exitCode = true
		case arg == "--quiet":
			opt.quiet = true
		case arg == "--cached" && verb == "diff-index":
			opt.cached = true
		case arg == "-r" && verb == "diff-tree":
			opt.recursive = true
		case arg == "--root" && verb == "diff-tree":
			opt.root = true
		case arg == "--no-commit-id" && verb == "diff-tree":
			opt.noCommit = true
		case arg == "--name-only":
			opt.nameOnly = true
		case arg == "--name-status":
			opt.nameStatus = true
		case arg == "-z":
			opt.nul = true
		case strings.HasPrefix(arg, "-"):
			return opt, ErrUnsupported
		case verb == "diff-files" || verb == "diff-index" && len(opt.revs) == 1:
			opt.paths = append(opt.paths, arg)
		default:
			opt.revs = append(opt.revs, arg)
		}
	}
	return opt, nil
}

type readDiffEntry struct {
	old, new object.TreeEntry
	status   byte
}

func readTreeChanges(base, target *object.Tree, recursive bool, paths []string) (map[string]readDiffEntry, error) {
	rows := map[string]readDiffEntry{}
	add := func(name string, from, to object.TreeEntry) {
		if len(paths) > 0 && !statusMatches(paths, name) {
			return
		}
		from.Mode, to.Mode = canonicalEntryMode(from.Mode), canonicalEntryMode(to.Mode)
		if from.Mode == to.Mode && from.Hash == to.Hash {
			return
		}
		status := byte('M')
		switch {
		case from.Mode == 0:
			status = 'A'
		case to.Mode == 0:
			status = 'D'
		case entryTypeClass(from.Mode) != entryTypeClass(to.Mode):
			status = 'T'
		}
		rows[name] = readDiffEntry{old: from, new: to, status: status}
	}
	if !recursive {
		old := map[string]object.TreeEntry{}
		for _, e := range base.Entries {
			old[e.Name] = e
		}
		for _, e := range target.Entries {
			add(e.Name, old[e.Name], e)
			delete(old, e.Name)
		}
		for name, e := range old {
			add(name, e, object.TreeEntry{})
		}
		return rows, nil
	}
	changes, err := object.DiffTree(base, target)
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		name := c.To.Name
		if name == "" {
			name = c.From.Name
		}
		add(name, c.From.TreeEntry, c.To.TreeEntry)
	}
	return rows, nil
}

func (opt readDiffOptions) render(rows map[string]readDiffEntry) string {
	names := make([]string, 0, len(rows))
	for name := range rows {
		names = append(names, name)
	}
	sort.Strings(names)
	sep := "\t"
	if opt.nul {
		sep = "\x00"
	}
	var b strings.Builder
	for _, name := range names {
		row := rows[name]
		switch {
		case opt.nameStatus:
			fmt.Fprintf(&b, "%c%s", row.status, sep)
		case !opt.nameOnly:
			fmt.Fprintf(&b, ":%06o %06o %s %s %c%s", uint32(row.old.Mode), uint32(row.new.Mode), row.old.Hash, row.new.Hash, row.status, sep)
		}
		b.WriteString(diffNameLine(name, opt.nul))
	}
	return b.String()
}

func nativeDiffTree(_ context.Context, dir string, args []string) (*ExecResult, error) {
	opt, err := parseReadDiff("diff-tree", args)
	if err != nil || len(opt.revs) < 1 || len(opt.revs) > 2 || (opt.nameOnly && opt.nameStatus) {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	paths, err := readPathspecs(repo, dir, opt.paths, true)
	if err != nil || (!opt.recursive && len(paths) > 0) {
		return nil, ErrUnsupported
	}
	first, err := resolveReadObject(repo, dir, opt.revs[0])
	if err != nil {
		return nil, ErrUnsupported
	}
	base := &object.Tree{}
	var target *object.Tree
	var header string
	if len(opt.revs) == 1 {
		obj, err := readPeeledObject(repo, first, true)
		commit, ok := obj.(*object.Commit)
		if err != nil || !ok {
			return nil, ErrUnsupported
		}
		if commit.NumParents() > 1 || (commit.NumParents() == 0 && !opt.root) {
			return &ExecResult{}, nil
		}
		base, target, err = historyTrees(commit)
		if err != nil {
			return nil, err
		}
		if !opt.noCommit {
			header = diffNameLine(commit.Hash.String(), opt.nul)
		}
	} else {
		second, err := resolveReadObject(repo, dir, opt.revs[1])
		if err != nil {
			return nil, ErrUnsupported
		}
		base, err = peelToTree(repo, first, &RevPath{Rev: opt.revs[0]})
		if err != nil {
			return nil, ErrUnsupported
		}
		target, err = peelToTree(repo, second, &RevPath{Rev: opt.revs[1]})
		if err != nil {
			return nil, ErrUnsupported
		}
	}
	rows, err := readTreeChanges(base, target, opt.recursive, paths)
	if err != nil {
		return nil, ErrUnsupported
	}
	if len(rows) == 0 {
		return &ExecResult{}, nil
	}
	if opt.quiet {
		return diffQuietResult(true)
	}
	return &ExecResult{Stdout: header + opt.render(rows), ExitCode: opt.status(rows)}, nil
}

func nativeDiffIndex(_ context.Context, dir string, args []string) (*ExecResult, error) {
	opt, err := parseReadDiff("diff-index", args)
	if err != nil || len(opt.revs) != 1 || (opt.nameOnly && opt.nameStatus && !opt.quiet) {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	hash, err := resolveReadObject(repo, dir, opt.revs[0])
	if err != nil {
		return nil, ErrUnsupported
	}
	base, err := peelToTree(repo, hash, &RevPath{Rev: opt.revs[0]})
	if err != nil {
		return nil, ErrUnsupported
	}
	paths, err := readPathspecs(repo, dir, opt.paths, true)
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, ErrUnsupported
	}
	var entries []*index.Entry
	unmerged := map[string]bool{}
	var scan *diffStatScan
	if !opt.cached {
		scan, err = newDiffStatScan(repo)
		if err != nil {
			return nil, err
		}
	}
	for _, e := range idx.Entries {
		if !statusMatches(paths, e.Name) {
			continue
		}
		if e.Stage != 0 {
			unmerged[e.Name] = true
			if opt.cached || scan == nil {
				continue
			}
		}
		if e.IntentToAdd {
			return nil, ErrUnsupported
		}
		entry := *e
		entry.Stage = 0
		if scan != nil {
			mode, dirty, err := scan.check(e)
			if err != nil {
				return nil, err
			}
			if mode == 0 {
				continue
			}
			entry.Mode = mode
			if dirty || e.Stage != 0 {
				entry.Hash = plumbing.ZeroHash
			}
		}
		entries = append(entries, &entry)
	}
	ov := &overlayStorer{EncodedObjectStorer: repo.Storer, mem: memory.NewStorage()}
	target, err := entriesTree(ov, entries)
	if err != nil {
		return nil, ErrUnsupported
	}
	rows, err := readTreeChanges(base, target, true, paths)
	if err != nil {
		return nil, ErrUnsupported
	}
	if opt.cached {
		for name := range unmerged {
			rows[name] = readDiffEntry{old: rows[name].old, status: 'U'}
		}
	}
	if opt.quiet {
		return diffQuietResult(len(rows) != 0)
	}
	return &ExecResult{Stdout: opt.render(rows), ExitCode: opt.status(rows)}, nil
}

type diffStatScan struct {
	wt                                      *gogit.Worktree
	root                                    string
	trustCTime, minimal, fileMode, symlinks bool
	status                                  gogit.Status
}

func newDiffStatScan(repo *gogit.Repository) (*diffStatScan, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	cfg, err := repo.Config()
	if err != nil {
		return nil, ErrUnsupported
	}
	core := cfg.Raw.Section("core")
	st, err := worktreeStatus(wt)
	if err != nil {
		return nil, ErrUnsupported
	}
	return &diffStatScan{
		wt: wt, root: wt.Filesystem.Root(), status: st, fileMode: coreFileMode(repo),
		trustCTime: !strings.EqualFold(core.Option("trustctime"), "false"),
		minimal:    strings.EqualFold(core.Option("checkStat"), "minimal"),
		symlinks:   !strings.EqualFold(core.Option("symlinks"), "false"),
	}, nil
}

func (s *diffStatScan) check(e *index.Entry) (filemode.FileMode, bool, error) {
	if e.SkipWorktree {
		return e.Mode, false, nil
	}
	if !filepath.IsLocal(filepath.FromSlash(e.Name)) {
		return 0, false, ErrUnsupported
	}
	if symlinkedParent(s.root, e.Name) != "" {
		return 0, true, nil
	}
	name := filepath.Join(s.root, filepath.FromSlash(e.Name))
	info, err := s.wt.Filesystem.Lstat(e.Name)
	if os.IsNotExist(err) {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, ErrUnsupported
	}
	if e.Mode == filemode.Submodule {
		st := s.status[e.Name]
		return e.Mode, (st != nil && st.Worktree == gogit.Modified) || submoduleDirt(name) != ' ', nil
	}
	if info.IsDir() {
		return 0, true, nil
	}
	mode, err := filemode.NewFromOSFileMode(info.Mode())
	if err != nil {
		return 0, false, ErrUnsupported
	}
	if (entryTypeClass(mode) == 1 && entryTypeClass(e.Mode) == 1 && !s.fileMode) ||
		(!s.symlinks && e.Mode == filemode.Symlink && entryTypeClass(mode) == 1) {
		mode = e.Mode
	}
	if canonicalEntryMode(mode) != canonicalEntryMode(e.Mode) {
		return mode, true, nil
	}
	if st := s.status[e.Name]; st != nil && st.Worktree == gogit.Modified {
		return mode, true, nil
	}
	dirty, err := indexStatChanged(name, e, s.trustCTime, s.minimal)
	return mode, dirty, err
}

func nativeDiffFiles(_ context.Context, dir string, args []string) (*ExecResult, error) {
	opt, err := parseReadDiff("diff-files", args)
	if err != nil || opt.nameOnly && opt.nameStatus || !opt.quiet && !opt.nameOnly && !opt.nameStatus {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	paths, err := readPathspecs(repo, dir, opt.paths, true)
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, ErrUnsupported
	}
	scan, err := newDiffStatScan(repo)
	if err != nil {
		return nil, err
	}
	rows := map[string]readDiffEntry{}
	for _, e := range idx.Entries {
		if !statusMatches(paths, e.Name) {
			continue
		}
		if e.Stage != 0 || e.IntentToAdd {
			if opt.quiet {
				return diffQuietResult(true)
			}
			return nil, ErrUnsupported
		}
		mode, dirty, err := scan.check(e)
		if err != nil {
			return nil, err
		}
		if dirty {
			if opt.quiet {
				return diffQuietResult(true)
			}
			status := byte('M')
			if mode == 0 {
				status = 'D'
			} else if entryTypeClass(mode) != entryTypeClass(e.Mode) {
				status = 'T'
			}
			rows[e.Name] = readDiffEntry{status: status}
		}
	}
	return &ExecResult{Stdout: opt.render(rows), ExitCode: opt.status(rows)}, nil
}

func (opt readDiffOptions) status(rows map[string]readDiffEntry) int {
	if opt.exitCode && len(rows) > 0 {
		return 1
	}
	return 0
}

func diffQuietResult(changed bool) (*ExecResult, error) {
	if changed {
		return &ExecResult{ExitCode: 1}, nil
	}
	return &ExecResult{}, nil
}

func historyTrees(commit *object.Commit) (base, target *object.Tree, err error) {
	base = &object.Tree{}
	if commit.NumParents() == 1 {
		parent, err := commit.Parent(0)
		if err != nil {
			return nil, nil, ErrUnsupported
		}
		base, err = parent.Tree()
		if err != nil {
			return nil, nil, ErrUnsupported
		}
	}
	target, err = commit.Tree()
	if err != nil {
		return nil, nil, ErrUnsupported
	}
	return base, target, nil
}
