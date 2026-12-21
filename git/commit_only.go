package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// commitOnlyPaths serves `git commit [options] [--] <pathspec>...`
// (git-commit(1), the default --only mode): the commit is HEAD's tree
// with the current worktree content of the listed paths, and nothing
// else. Changes staged for other paths are neither committed nor lost:
// they are still staged afterwards.
//
// The second result is nil when the commit was made; otherwise it is the
// refusal to return to the caller, worded as host git words it.
func commitOnlyPaths(repo *gogit.Repository, wt *gogit.Worktree, dir string, specs []string, msg string, opts *gogit.CommitOptions) (plumbing.Hash, *ExecResult, error) {
	root := wt.Filesystem.Root()
	orig, err := repo.Storer.Index()
	if err != nil {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	type blob struct {
		hash plumbing.Hash
		mode filemode.FileMode
	}
	head := map[string]blob{}
	if ref, herr := repo.Head(); herr == nil {
		c, cerr := repo.CommitObject(ref.Hash())
		if cerr != nil {
			return plumbing.ZeroHash, nil, ErrUnsupported
		}
		tree, terr := c.Tree()
		if terr != nil {
			return plumbing.ZeroHash, nil, ErrUnsupported
		}
		walker := object.NewTreeWalker(tree, true, nil)
		for {
			name, entry, werr := walker.Next()
			if werr != nil {
				break
			}
			if entry.Mode == filemode.Dir {
				continue
			}
			head[name] = blob{entry.Hash, entry.Mode}
		}
		walker.Close()
	}

	// A pathspec selects only files git knows: in the index or in HEAD.
	known := map[string]bool{}
	for _, e := range orig.Entries {
		known[e.Name] = true
	}
	for name := range head {
		known[name] = true
	}
	selected := map[string]bool{}
	for _, spec := range specs {
		rel := filepath.ToSlash(filepath.Clean(relToRepoRoot(root, dir, spec)))
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return plumbing.ZeroHash, &ExecResult{Stderr: fmt.Sprintf("fatal: %s: '%s' is outside repository at '%s'\n", spec, spec, root), ExitCode: 128}, nil
		}
		glob := pathspecGlob(rel)
		matched := false
		for name := range known {
			ok := rel == "." || name == rel || strings.HasPrefix(name, rel+"/")
			if !ok && glob != nil {
				ok = glob.MatchString(name)
			}
			if ok {
				selected[name], matched = true, true
			}
		}
		if !matched {
			return plumbing.ZeroHash, &ExecResult{Stderr: fmt.Sprintf("error: pathspec '%s' did not match any file(s) known to git\n", spec), ExitCode: 1}, nil
		}
	}

	// Stage the listed paths from the worktree. The index that results is
	// the one the repository keeps after the commit.
	inIndex := map[string]*index.Entry{}
	for _, e := range orig.Entries {
		inIndex[e.Name] = e
	}
	// wt.Add and wt.Remove rewrite the index. Capture the original race
	// boundary before either can advance it.
	originalIndex, _ := os.Stat(repoIndexPath(repo, wt))
	before, beforeMode := indexSnapshot(repo), indexModes(repo)
	links := map[string]plumbing.Hash{}
	for name := range selected {
		full := filepath.Join(root, filepath.FromSlash(name))
		e := inIndex[name]
		if e != nil && e.Mode == filemode.Submodule {
			// A gitlink records the checkout's HEAD; without a checkout
			// the recorded commit stands, as with host git.
			if _, serr := os.Stat(filepath.Join(full, ".git")); serr == nil {
				if sub, oerr := openCheckout(full); oerr == nil {
					if h, herr := sub.Head(); herr == nil {
						links[name] = h.Hash()
					}
				}
			}
			continue
		}
		if fi, serr := os.Lstat(full); serr == nil && !fi.IsDir() {
			if _, aerr := wt.Add(name); aerr != nil {
				return plumbing.ZeroHash, nil, ErrUnsupported
			}
		} else if e != nil {
			if _, rerr := wt.Remove(name); rerr != nil {
				return plumbing.ZeroHash, nil, ErrUnsupported
			}
		}
	}
	if err := finishAdd(repo, root, before, beforeMode); err != nil {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	after, err := repo.Storer.Index()
	if err != nil {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	for _, e := range after.Entries {
		if h, ok := links[e.Name]; ok {
			e.Hash = h
		}
		// Git's racy-clean check compares file mtimes to the index mtime.
		// Restoring this index makes it newer, so force a content check for
		// untouched entries that could have raced the old index. Some Git
		// builds compare only whole seconds. Never change the staged blob.
		if !selected[e.Name] && e.Mode.IsFile() && (originalIndex == nil || e.ModifiedAt.Unix() >= originalIndex.ModTime().Unix()) {
			e.Size = 0
		}
	}

	// The commit's index: HEAD for every other path, the staged entry for
	// each listed one.
	only := &index.Index{Version: after.Version}
	for name, b := range head {
		if !selected[name] {
			only.Entries = append(only.Entries, &index.Entry{Name: name, Hash: b.hash, Mode: b.mode})
		}
	}
	for _, e := range after.Entries {
		if selected[e.Name] {
			c := *e
			only.Entries = append(only.Entries, &c)
		}
	}
	sort.Slice(only.Entries, func(i, j int) bool { return only.Entries[i].Name < only.Entries[j].Name })

	if err := repo.Storer.SetIndex(only); err != nil {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	hash, cerr := wt.Commit(msg, opts)
	// Whatever the commit did, the repository gets its own index back.
	if err := repo.Storer.SetIndex(after); err != nil {
		return plumbing.ZeroHash, nil, fmt.Errorf("git commit: the index could not be restored after the commit: %w; run `git reset` to rebuild it from HEAD", err)
	}
	if errors.Is(cerr, gogit.ErrEmptyCommit) {
		return plumbing.ZeroHash, &ExecResult{Stdout: "no changes added to commit\n", ExitCode: 1}, nil
	}
	if cerr != nil {
		return plumbing.ZeroHash, nil, ErrUnsupported
	}
	return hash, nil, nil
}

// pathspecGlob compiles a pathspec that has wildcards, or returns nil for
// a literal one. As in git, * and ? also match a slash.
func pathspecGlob(spec string) *regexp.Regexp {
	if !strings.ContainsAny(spec, "*?[") {
		return nil
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(spec); i++ {
		switch c := spec[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			end := strings.IndexByte(spec[i+1:], ']')
			if end < 1 {
				b.WriteString(regexp.QuoteMeta("["))
				continue
			}
			class := spec[i+1 : i+1+end]
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i += end + 1
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil
	}
	return re
}
