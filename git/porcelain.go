package git

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// porcelainState is the corrected change model behind every native verb
// whose output callers diff to make decisions (status, ls-files, diff).
// It compares the index directly against HEAD's tree for X (index vs HEAD)
// and pairs that with worktreeStatus repairs for Y (worktree vs index) and
// untracked paths. Anything it cannot reproduce exactly as host git does
// is reported through unsupported, and the verb declines (ErrUnsupported)
// rather than print a plausible-looking wrong answer.
type porcelainState struct {
	idx       *index.Index
	tracked   map[string][2]byte // path → XY (index vs HEAD, worktree vs index)
	untracked []string           // every untracked, non-ignored file
	// unsupported names the first shape host git renders that this model
	// does not (merge conflicts, staged renames); empty when exact.
	unsupported string
}

func loadPorcelainState(repo *gogit.Repository, wt *gogit.Worktree) (*porcelainState, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	ps := &porcelainState{idx: idx, tracked: map[string][2]byte{}}
	idxMap := make(map[string]*index.Entry, len(idx.Entries))
	for _, e := range idx.Entries {
		switch {
		case e.Stage != 0: // a merged entry is stage 0 (go-git's index.Merged is 1)
			ps.unsupported = "unmerged index entries"
			return ps, nil
		case e.IntentToAdd:
			ps.unsupported = "intent-to-add index entries"
			return ps, nil
		case e.SkipWorktree:
			ps.unsupported = "skip-worktree index entries"
			return ps, nil
		}
		idxMap[e.Name] = e
	}
	head, err := headEntries(repo)
	if err != nil {
		return nil, err
	}
	st, err := worktreeStatus(wt)
	if err != nil {
		return nil, err
	}
	wtLetter := map[string]byte{}
	for path, fs := range st {
		if fs.Staging == gogit.Untracked && fs.Worktree == gogit.Untracked {
			ps.untracked = append(ps.untracked, path)
			continue
		}
		if y := statusLetter(fs.Worktree); y != ' ' {
			wtLetter[path] = y
		}
	}
	sort.Strings(ps.untracked)

	root0 := wt.Filesystem.Root()
	for name, e := range idxMap {
		he, inHead := head[name]
		x := indexVsHeadLetter(he, inHead, e, true)
		y := wtLetter[name]
		if y == 0 {
			y = ' '
		}
		if y == 'M' && worktreeTypeChanged(root0, e) {
			y = 'T'
		}
		if x != ' ' || y != ' ' {
			ps.tracked[name] = [2]byte{x, y}
		}
	}
	for name, he := range head {
		if _, inIdx := idxMap[name]; !inIdx {
			// Deleted from the index: X is 'D' whether the file is absent
			// on disk, still present as untracked, or ignored on disk.
			x := indexVsHeadLetter(he, true, nil, false)
			ps.tracked[name] = [2]byte{x, ' '}
		}
	}

	// gitattributes text/eol rules normalize line endings in ways not
	// reproduced here; they only matter for a changed file holding CR.
	rules := loadEOLRules(root0)
	check := func(path string) bool {
		return fileHasCR(filepath.Join(root0, filepath.FromSlash(path))) && rules.applies(path)
	}
	for path, xy := range ps.tracked {
		if xy[1] == 'M' && check(path) {
			ps.unsupported = "gitattributes eol rules"
			return ps, nil
		}
	}
	for _, path := range ps.untracked {
		if check(path) {
			ps.unsupported = "gitattributes eol rules"
			return ps, nil
		}
	}

	// Submodule content: " m" modified tracked content, " ?" untracked
	// content only. A moved pin (" M") is already in st.
	root := wt.Filesystem.Root()
	for _, e := range idx.Entries {
		if e.Mode != filemode.Submodule {
			continue
		}
		if xy, ok := ps.tracked[e.Name]; ok && xy[1] != ' ' {
			continue
		}
		if y := submoduleDirt(filepath.Join(root, filepath.FromSlash(e.Name))); y != ' ' {
			xy := ps.tracked[e.Name]
			if xy[0] == 0 {
				xy[0] = ' '
			}
			xy[1] = y
			ps.tracked[e.Name] = xy
		}
	}

	var added, deleted bool
	for _, xy := range ps.tracked {
		added = added || xy[0] == 'A'
		deleted = deleted || xy[0] == 'D'
	}
	if added && deleted {
		// Host git pairs similar ones into renames (status R, diff
		// R100); the native model does not draw them.
		var base *object.Tree
		if ref, err := repo.Head(); err == nil {
			if c, err := repo.CommitObject(ref.Hash()); err == nil {
				base, _ = c.Tree()
			}
		}
		if renamed, err := stagedRenames(repo, base); err != nil || renamed {
			ps.unsupported = unsupportedRenames
		}
	}
	return ps, nil
}

// canonicalEntryMode folds git's legacy 0100664 mode into 0100644, as git
// and go-git's tree walker do when reading tree entries.
func canonicalEntryMode(m filemode.FileMode) filemode.FileMode {
	if m == filemode.Deprecated {
		return filemode.Regular
	}
	return m
}

// entryTypeClass groups regular and executable files together so a mode-bit
// flip (100644 <-> 100755) reports 'M' while regular/executable <-> symlink
// <-> gitlink reports 'T', matching git status and git diff.
func entryTypeClass(m filemode.FileMode) int {
	switch canonicalEntryMode(m) {
	case filemode.Regular, filemode.Executable:
		return 1
	case filemode.Symlink:
		return 2
	case filemode.Submodule:
		return 3
	default:
		return 0
	}
}

func indexVsHeadLetter(he object.TreeEntry, inHead bool, ie *index.Entry, inIdx bool) byte {
	switch {
	case inIdx && !inHead:
		return 'A'
	case !inIdx && inHead:
		return 'D'
	case !inIdx && !inHead:
		return ' '
	}
	hm, im := canonicalEntryMode(he.Mode), canonicalEntryMode(ie.Mode)
	if he.Hash == ie.Hash && hm == im {
		return ' '
	}
	if entryTypeClass(hm) != entryTypeClass(im) {
		return 'T'
	}
	return 'M'
}

func worktreeTypeChanged(root string, e *index.Entry) bool {
	fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Name)))
	if err != nil {
		return false
	}
	onDiskSymlink := fi.Mode()&os.ModeSymlink != 0
	onDiskRegular := fi.Mode().IsRegular()
	switch canonicalEntryMode(e.Mode) {
	case filemode.Regular, filemode.Executable:
		return onDiskSymlink
	case filemode.Symlink:
		return onDiskRegular
	case filemode.Submodule:
		return onDiskSymlink || onDiskRegular
	default:
		return false
	}
}

// unsupportedRenames is the reason a diff given --no-renames may ignore.
const unsupportedRenames = "staged renames"

func fileHasCR(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.IndexByte(string(data), '\r') >= 0
}

func statusLetter(c gogit.StatusCode) byte {
	switch c {
	case gogit.Unmodified, gogit.Untracked:
		return ' '
	default:
		return byte(c)
	}
}

// headEntries returns every non-directory entry (blobs and gitlinks) in
// HEAD's tree. An unborn HEAD returns an empty map and nil error.
func headEntries(repo *gogit.Repository) (map[string]object.TreeEntry, error) {
	out := map[string]object.TreeEntry{}
	ref, err := repo.Head()
	if err != nil {
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			return out, nil
		}
		return nil, err
	}
	c, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return nil, err
	}
	tree, err := c.Tree()
	if err != nil {
		return nil, err
	}
	w := object.NewTreeWalker(tree, true, nil)
	defer w.Close()
	for {
		name, entry, err := w.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
		if entry.Mode != filemode.Dir {
			out[name] = entry
		}
	}
	return out, nil
}

// submoduleDirt reports 'm' (tracked content changed), '?' (only
// untracked content) or ' ' for the submodule checkout at dir.
func submoduleDirt(dir string) byte {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		return ' '
	}
	sub, err := openCheckout(dir)
	if err != nil {
		return ' '
	}
	swt, err := sub.Worktree()
	if err != nil {
		return ' '
	}
	st, err := worktreeStatus(swt)
	if err != nil {
		return ' '
	}
	dirt := byte(' ')
	for _, fs := range st {
		if fs.Worktree == gogit.Untracked && fs.Staging == gogit.Untracked {
			dirt = '?'
			continue
		}
		if fs.Worktree != gogit.Unmodified || fs.Staging != gogit.Unmodified {
			return 'm'
		}
	}
	return dirt
}

// sortedTracked returns the tracked-change paths in byte order.
func (ps *porcelainState) sortedTracked() []string {
	out := make([]string, 0, len(ps.tracked))
	for p := range ps.tracked {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// collapsedUntracked applies host git's default -unormal rendering: an
// untracked file inside a directory that holds no tracked path is shown
// as that outermost directory ("dir/").
func (ps *porcelainState) collapsedUntracked(specs ...string) []string {
	indexDirs := map[string]bool{}
	for _, e := range ps.idx.Entries {
		for d := pathDir(e.Name); d != ""; d = pathDir(d) {
			indexDirs[d] = true
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range ps.untracked {
		shown := p
		parts := strings.Split(p, "/")
		for i := 1; i < len(parts); i++ {
			d := strings.Join(parts[:i], "/")
			if !indexDirs[d] && statusMatches(specs, d+"/") {
				shown = d + "/"
				break
			}
		}
		if !seen[shown] {
			seen[shown] = true
			out = append(out, shown)
		}
	}
	sort.Strings(out)
	return out
}

func pathDir(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// quotePath renders a path the way host git does with core.quotePath
// on (the default): C-style quoting when the path holds a control
// character, a double quote, a backslash or a non-ASCII byte — and, for
// status output (sp), a space.
func quotePath(p string, sp bool) string {
	needs := false
	for i := 0; i < len(p); i++ {
		c := p[i]
		if c < 0x20 || c == 0x7f || c >= 0x80 || c == '"' || c == '\\' || (sp && c == ' ') {
			needs = true
			break
		}
	}
	if !needs {
		return p
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\v':
			b.WriteString(`\v`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if c < 0x20 || c == 0x7f || c >= 0x80 {
				fmt.Fprintf(&b, "\\%03o", c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// ignoredFiles lists, sorted, every file on disk under root that is neither
// in the index nor untracked: what `status --ignored -uall` prints as "!!".
// Gitlink (submodule) directories are skipped as host git skips them; an
// untracked nested repository is host git's to render, so it stays loud.
func ignoredFiles(root string, ps *porcelainState) ([]string, error) {
	known := make(map[string]bool, len(ps.idx.Entries)+len(ps.untracked))
	gitlinks := map[string]bool{}
	for _, e := range ps.idx.Entries {
		known[e.Name] = true
		if e.Mode == filemode.Submodule {
			gitlinks[e.Name] = true
		}
	}
	for _, p := range ps.untracked {
		known[p] = true
	}
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			if gitlinks[rel] {
				return filepath.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil {
				return ErrUnsupported // an untracked or ignored nested repository
			}
			return nil
		}
		if d.Name() == ".git" && filepath.Dir(rel) == "." {
			return nil
		}
		if !known[rel] {
			out = append(out, rel)
		}
		return nil
	})
	if errors.Is(err, ErrUnsupported) {
		return nil, ErrUnsupported
	}
	if err != nil {
		return nil, ErrUnsupported
	}
	sort.Strings(out)
	return out, nil
}
