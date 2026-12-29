package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitattributes"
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
func commitOnlyPaths(repo *gogit.Repository, wt *gogit.Worktree, dir string, specs []string, msg *string, opts *gogit.CommitOptions, summary *string, hooks func(*index.Index) (*ExecResult, error), beforeCommit func() (*ExecResult, error)) (plumbing.Hash, *ExecResult, error) {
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
	submodules := indexedGitlinks(orig)
	for _, spec := range specs {
		name, err := writePath(root, dir, spec)
		if err == nil {
			if err := submoduleAncestor(submodules, name); err != nil {
				return plumbing.ZeroHash, nil, err
			}
		}
	}
	names, res, err := selectWritePaths(root, dir, specs, known, true)
	if res != nil || err != nil {
		return plumbing.ZeroHash, res, err
	}
	filter := newEOLFilter(repo, root)
	for _, name := range names {
		if err := filter.refuseConversion(name); err != nil {
			return plumbing.ZeroHash, nil, err
		}
	}
	selected := map[string]bool{}
	blocked := map[string]bool{}
	for _, name := range names {
		selected[name] = true
		if symlinkedParent(root, name) != "" {
			blocked[name] = true
			continue
		}
		info, err := os.Lstat(filepath.Join(root, name))
		if err != nil && !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR) {
			return plumbing.ZeroHash, nil, err
		}
		if info != nil && !info.IsDir() && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			return plumbing.ZeroHash, nil, ErrUnsupported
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
		if !blocked[name] && e != nil && e.Mode == filemode.Submodule {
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
		if !blocked[name] {
			fi, serr := os.Lstat(full)
			if serr != nil && !os.IsNotExist(serr) && !errors.Is(serr, syscall.ENOTDIR) {
				return plumbing.ZeroHash, nil, serr
			}
			if serr == nil && fi.IsDir() {
				return plumbing.ZeroHash, &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("fatal: cannot commit directory %q as a file\n", name)}, nil
			}
			if serr == nil {
				if _, aerr := wt.Add(name); aerr != nil {
					return plumbing.ZeroHash, nil, aerr
				}
				continue
			}
		}
		if e != nil {
			// Missing leaves include descendants hidden by a replacement file.
			if err := unindexPath(repo, name); err != nil {
				return plumbing.ZeroHash, nil, err
			}
		}
	}
	if err := finishAdd(repo, root, before, beforeMode); err != nil {
		return plumbing.ZeroHash, nil, err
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
			*only.Add(e.Name) = *e
		}
	}
	only.ResolveInsertions()
	sort.Slice(only.Entries, func(i, j int) bool { return only.Entries[i].Name < only.Entries[j].Name })

	if hooks != nil {
		if res, err := hooks(only); res != nil || err != nil {
			return plumbing.ZeroHash, res, err
		}
	}
	previewTree, _, err := previewIndexTree(repo, only)
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	if summary != nil {
		*summary, err = partialCommitSummaryTree(repo, previewTree, opts.Amend)
		if err != nil {
			return plumbing.ZeroHash, nil, err
		}
	}
	if beforeCommit != nil {
		if res, err := beforeCommit(); res != nil || err != nil {
			return plumbing.ZeroHash, res, err
		}
	}
	if err := repo.Storer.SetIndex(after); err != nil {
		return plumbing.ZeroHash, nil, err
	}
	hash, cerr := wt.CommitIndex(*msg, opts, only)
	var empty *ExecResult
	if errors.Is(cerr, gogit.ErrEmptyCommit) {
		var err error
		empty, err = commitNoChanges(repo, wt, dir)
		if err != nil {
			return plumbing.ZeroHash, nil, err
		}
		empty.ExitCode = 1
	}
	if empty != nil {
		return plumbing.ZeroHash, empty, nil
	}
	if cerr != nil {
		return plumbing.ZeroHash, nil, cerr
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

// partialCommitSummary computes the usual shortstat and mode summary before
// the commit moves HEAD, so an unsupported diff shape can be refused safely.
func partialCommitSummary(repo *gogit.Repository, treeHash plumbing.Hash, amend bool) (string, error) {
	tree, err := repo.TreeObject(treeHash)
	if err != nil {
		return "", err
	}
	return partialCommitSummaryTree(repo, tree, amend)
}

func partialCommitSummaryTree(repo *gogit.Repository, tree *object.Tree, amend bool) (string, error) {
	base := &object.Tree{}
	if tip, err := repo.Head(); err == nil {
		c, err := repo.CommitObject(tip.Hash())
		if err != nil {
			return "", err
		}
		if amend && len(c.ParentHashes) > 0 {
			c, err = c.Parent(0)
			if err != nil {
				return "", err
			}
		}
		if !amend || tip.Hash() != c.Hash {
			base, err = c.Tree()
			if err != nil {
				return "", err
			}
		}
	} else if !errors.Is(err, plumbing.ErrReferenceNotFound) {
		return "", err
	}
	return commitTreeSummary(repo, base, tree)
}

func isBinaryDiffBuffer(s string) bool {
	return strings.IndexByte(s[:min(len(s), 8000)], 0) >= 0
}

func commitTreeSummary(repo *gogit.Repository, base, tree *object.Tree) (string, error) {
	changes, err := comparisonChanges(base, tree, false, nil)
	if err != nil || len(changes) == 0 {
		return "", err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return "", err
	}
	root := wt.Filesystem.Root()
	quoteHighBytes := true
	if quote, _, qerr := ConfigGet(root, "core.quotePath"); qerr == nil && disabledStatusBool(quote) {
		quoteHighBytes = false
	}
	attrs := newEOLFilter(repo, root)
	checkDiffAttr := func(name string) (gitattributes.Attribute, error) {
		if name == "" {
			return nil, nil
		}
		var diffAttr gitattributes.Attribute
		attrs.visitAttrs(name, func(a gitattributes.Attribute) {
			if a.Name() == "diff" {
				diffAttr = a
			}
		})
		if diffAttr != nil && valueOf(diffAttr) != "" {
			return nil, ErrUnsupported
		}
		return diffAttr, nil
	}
	sideBinary := func(attr gitattributes.Attribute, content string) bool {
		if attr != nil {
			if attr.IsUnset() {
				return true
			}
			if attr.IsSet() {
				return false
			}
		}
		return isBinaryDiffBuffer(content)
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return "", err
	}
	insertions, deletions := 0, 0
	for _, c := range changes {
		fromAttr, err := checkDiffAttr(c.From.Name)
		if err != nil {
			return "", err
		}
		toAttr, err := checkDiffAttr(c.To.Name)
		if err != nil {
			return "", err
		}
		if c.From.Name != "" && c.To.Name != "" &&
			c.From.TreeEntry.Hash == c.To.TreeEntry.Hash &&
			entryTypeClass(c.From.TreeEntry.Mode) == entryTypeClass(c.To.TreeEntry.Mode) {
			continue
		}
		before, err := changeSideContent(c.From)
		if err != nil {
			return "", err
		}
		after, err := changeSideContent(c.To)
		if err != nil {
			return "", err
		}
		fromBin := c.From.Name != "" && sideBinary(fromAttr, before)
		toBin := c.To.Name != "" && sideBinary(toAttr, after)
		if c.From.Name != "" && c.To.Name != "" && entryTypeClass(c.From.TreeEntry.Mode) != entryTypeClass(c.To.TreeEntry.Mode) {
			if !fromBin {
				deletions += len(diffSplitLines(before))
			}
			if !toBin {
				insertions += len(diffSplitLines(after))
			}
			continue
		}
		if fromBin || toBin {
			continue
		}
		diff := newLineDiff(diffSplitLines(before), diffSplitLines(after), indent)
		if diff.declined {
			return "", ErrUnsupported
		}
		for _, added := range diff.cb {
			if added {
				insertions++
			}
		}
		for _, deleted := range diff.ca {
			if deleted {
				deletions++
			}
		}
	}
	modeSummary, err := commitModeSummaryQuoted(changes, quoteHighBytes)
	if err != nil {
		return "", err
	}
	plural := func(n int, word string) string {
		if n != 1 {
			return word + "s"
		}
		return word
	}
	var out strings.Builder
	fmt.Fprintf(&out, " %d %s changed", len(changes), plural(len(changes), "file"))
	if insertions > 0 || deletions == 0 {
		fmt.Fprintf(&out, ", %d %s(+)", insertions, plural(insertions, "insertion"))
	}
	if deletions > 0 || insertions == 0 {
		fmt.Fprintf(&out, ", %d %s(-)", deletions, plural(deletions, "deletion"))
	}
	out.WriteByte('\n')
	out.WriteString(modeSummary)
	return out.String(), nil
}

func commitModeSummary(changes object.Changes) string {
	s, _ := commitModeSummaryQuoted(changes, true)
	return s
}

func commitModeSummaryQuoted(changes object.Changes, quoteHighBytes bool) (string, error) {
	var out strings.Builder
	for _, c := range changes {
		from, to := c.From.TreeEntry.Mode, c.To.TreeEntry.Mode
		switch {
		case c.From.Name == "":
			fmt.Fprintf(&out, " create mode %06o %s\n", to, quoteStatusPath(c.To.Name, false, quoteHighBytes))
		case c.To.Name == "":
			fmt.Fprintf(&out, " delete mode %06o %s\n", from, quoteStatusPath(c.From.Name, false, quoteHighBytes))
		case isRename(c):
			score, err := similarity(c)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&out, " rename %s (%d%%)\n", renameDisplayQuoted(c.From.Name, c.To.Name, quoteHighBytes), score)
			if from != to {
				fmt.Fprintf(&out, " mode change %06o => %06o\n", from, to)
			}
		case from != to:
			fmt.Fprintf(&out, " mode change %06o => %06o %s\n", from, to, quoteStatusPath(c.To.Name, false, quoteHighBytes))
		}
	}
	return out.String(), nil
}
