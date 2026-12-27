package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/index"
)

func nativeMv(_ context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var force, skip, end, dry, verbose bool
	var operands []string
	for _, arg := range args {
		switch {
		case end || !strings.HasPrefix(arg, "-") || arg == "-":
			operands = append(operands, arg)
		case arg == "--":
			end = true
		case arg == "--dry-run":
			dry = true
		case arg == "--verbose":
			verbose = true
		case arg == "--force":
			force = true
		case !strings.HasPrefix(arg, "--"):
			for _, flag := range arg[1:] {
				switch flag {
				case 'n':
					dry = true
				case 'v':
					verbose = true
				case 'f':
					force = true
				case 'k':
					skip = true
				default:
					return nil, ErrUnsupported
				}
			}
		default:
			return nil, ErrUnsupported
		}
	}
	if len(operands) < 2 {
		return &ExecResult{ExitCode: 129, Stderr: "usage: git mv <source>... <destination>\n"}, nil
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
	root := wt.Filesystem.Root()
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	rules, err := newPathRules(repo)
	if err != nil {
		return nil, err
	}
	destArg := operands[len(operands)-1]
	dest, err := writePath(root, dir, destArg)
	if err != nil {
		return writePathFailure(err)
	}
	dest = strings.TrimSuffix(dest, "/")
	di, _ := os.Lstat(filepath.Join(root, dest))
	toDir := di != nil && di.IsDir()
	if !toDir && (len(operands) > 2 || strings.HasSuffix(destArg, "/")) {
		return &ExecResult{ExitCode: 128, Stderr: "fatal: destination is not a directory\n"}, nil
	}
	type move struct {
		from, to string
		entries  []*index.Entry
	}
	links := indexedGitlinks(idx)
	var moves []move
	var checks strings.Builder
	used := map[string]bool{}
	for _, arg := range operands[:len(operands)-1] {
		from, err := writePath(root, dir, arg)
		if err != nil {
			return writePathFailure(err)
		}
		from = strings.TrimSuffix(from, "/")
		to := dest
		if toDir {
			to = filepath.ToSlash(filepath.Join(dest, filepath.Base(from)))
		}
		if err := submoduleAncestor(links, to); err != nil {
			return nil, err
		}
		if nestedWorktreePath(root, from) || nestedWorktreePath(root, to) {
			return nil, ErrUnsupported
		}
		if dry {
			fmt.Fprintf(&checks, "Checking rename of '%s' to '%s'\n", from, to)
		}
		srcStat, srcErr := os.Lstat(filepath.Join(root, from))
		dstStat, dstErr := os.Lstat(filepath.Join(root, to))
		if symlinkedParent(root, from) != "" || symlinkedParent(root, to) != "" {
			return nil, fmt.Errorf("cannot move through a symbolic link")
		}
		directory := srcErr == nil && srcStat.IsDir()
		if directory {
			if err := guardNestedRepositories(filepath.Join(root, from), "mv"); err != nil {
				return nil, err
			}
		}
		var entries []*index.Entry
		var problem string
		switch {
		case from == to || directory && strings.HasPrefix(to, from+"/"):
			problem = "can not move directory into itself"
		case srcErr != nil || used[from]:
			problem = "bad source"
		case dstErr == nil && (directory || !force) && !(ignoresCase(root) && strings.EqualFold(from, to) && os.SameFile(srcStat, dstStat)) || used[to]:
			problem = "destination exists"
		case dstErr == nil && !directory && !dstStat.Mode().IsRegular() && dstStat.Mode()&os.ModeSymlink == 0:
			problem = "Cannot overwrite"
		case dstErr != nil && !os.IsNotExist(dstErr):
			problem = "bad destination"
		}
		if problem == "" {
			for _, e := range idx.Entries {
				if directory && e.Name == from && e.Mode.IsFile() {
					problem = "source directory is empty"
					break
				}
				if e.Name == from || directory && strings.HasPrefix(e.Name, from+"/") {
					if e.Stage != 0 || e.IntentToAdd || e.SkipWorktree || !e.Mode.IsFile() {
						return nil, ErrUnsupported
					}
					next := to + strings.TrimPrefix(e.Name, from)
					if directory {
						if dry {
							fmt.Fprintf(&checks, "Checking rename of '%s' to '%s'\n", e.Name, next)
						}
						if _, err := os.Lstat(filepath.Join(root, e.Name)); err != nil {
							if skip && os.IsNotExist(err) {
								continue
							}
							return &ExecResult{Stdout: checks.String(), ExitCode: 128, Stderr: fmt.Sprintf("fatal: bad source, source=%s, destination=%s\n", e.Name, next)}, nil
						}
					}
					entries = append(entries, e)
					if err := rules.check(next, e.Mode); err != nil {
						return nil, err
					}
					continue
				}
				if e.Name == to && (directory || e.Stage != 0 || !force && dstErr != nil) {
					return nil, fmt.Errorf("%w: index path conflicts with destination %q", ErrUnsupported, to)
				}
			}
			if len(entries) == 0 && problem == "" {
				problem = "not under version control"
			}
		}
		if problem == "" {
			parent, err := os.Stat(filepath.Join(root, filepath.Dir(to)))
			if err != nil || !parent.IsDir() {
				problem = "bad destination"
			}
		}
		if problem != "" {
			if skip {
				continue
			}
			return &ExecResult{Stdout: checks.String(), ExitCode: 128, Stderr: fmt.Sprintf("fatal: %s, source=%s, destination=%s\n", problem, from, to)}, nil
		}
		for _, prior := range moves {
			for _, earlier := range []string{prior.from, prior.to} {
				for _, current := range []string{from, to} {
					if strings.HasPrefix(earlier, current+"/") || strings.HasPrefix(current, earlier+"/") {
						return nil, ErrUnsupported
					}
				}
			}
		}
		moves = append(moves, move{from, to, entries})
		used[from], used[to] = true, true
	}
	var out strings.Builder
	out.WriteString(checks.String())
	if dry || verbose {
		for _, m := range moves {
			fmt.Fprintf(&out, "Renaming %s to %s\n", m.from, m.to)
			for _, e := range m.entries {
				if e.Name != m.from {
					fmt.Fprintf(&out, "Renaming %s to %s\n", e.Name, m.to+strings.TrimPrefix(e.Name, m.from))
				}
			}
		}
	}
	if dry {
		return &ExecResult{Stdout: out.String()}, nil
	}
	worktree, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer worktree.Close()
	for _, m := range moves {
		if err := worktree.Rename(m.from, m.to); err != nil {
			return nil, err
		}
		_, _ = idx.Remove(m.to)
		for _, e := range m.entries {
			e.Name = m.to + strings.TrimPrefix(e.Name, m.from)
			idx.MarkInserted(e)
		}
	}
	if len(moves) > 0 {
		idx.Cache = nil
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}
	return &ExecResult{Stdout: out.String()}, nil
}
