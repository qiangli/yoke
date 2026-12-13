package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// diffStatEntry is one rendered `diff --stat` row.
type diffStatEntry struct {
	path     string
	isBinary bool
	oldSize  int64
	newSize  int64
	total    int
	ins      int
	del      int
}

// renderStat renders entries the way host git does when output is not
// a terminal (default width 80, no scaling or truncation). It declines
// (ErrUnsupported) anything that would need scaling or truncation to
// match, and mixed binary+text output whose count column width git
// derives in ways this model does not reproduce.
func renderStat(entries []diffStatEntry) (string, error) {
	if len(entries) == 0 {
		return "", nil
	}
	hasBinary := false
	hasText := false
	for _, e := range entries {
		if e.isBinary {
			hasBinary = true
		} else {
			hasText = true
		}
	}
	if hasBinary && hasText {
		return "", ErrUnsupported
	}

	// Display names use host quoting (core.quotePath on by default).
	displays := make([]string, len(entries))
	nameWidth := 0
	for i, e := range entries {
		d := quotePath(e.path, false)
		displays[i] = d
		if len(d) > nameWidth {
			nameWidth = len(d)
		}
	}
	countWidth := 0
	maxTotal := 0
	for _, e := range entries {
		if e.isBinary {
			continue
		}
		if n := len(strconv.Itoa(e.total)); n > countWidth {
			countWidth = n
		}
		if e.total > maxTotal {
			maxTotal = e.total
		}
	}
	// Width check: any line longer than the default width 80 needs
	// scaling (graph) or truncation (name) — decline.
	for _, e := range entries {
		if e.isBinary {
			suffix := fmt.Sprintf(" Bin %d -> %d bytes", e.oldSize, e.newSize)
			if 1+nameWidth+3+len(suffix) > 80 {
				return "", ErrUnsupported
			}
			continue
		}
		var lineLen int
		if e.total == 0 {
			lineLen = 1 + nameWidth + 3 + countWidth
		} else {
			lineLen = 1 + nameWidth + 3 + countWidth + 1 + e.total
		}
		if lineLen > 80 {
			return "", ErrUnsupported
		}
	}

	var b strings.Builder
	totalIns, totalDel := 0, 0
	for i, e := range entries {
		display := displays[i]
		if e.isBinary {
			fmt.Fprintf(&b, " %-*s | Bin %d -> %d bytes\n", nameWidth, display, e.oldSize, e.newSize)
			continue
		}
		totalIns += e.ins
		totalDel += e.del
		if e.total == 0 {
			fmt.Fprintf(&b, " %-*s | %*d\n", nameWidth, display, countWidth, e.total)
		} else {
			graph := strings.Repeat("+", e.ins) + strings.Repeat("-", e.del)
			fmt.Fprintf(&b, " %-*s | %*d %s\n", nameWidth, display, countWidth, e.total, graph)
		}
	}
	// Summary: " N file(s) changed[, M insertion(s)(+)][, K deletion(s)(-)]"
	// A zero side is omitted unless both are zero.
	fileWord := "files"
	if len(entries) == 1 {
		fileWord = "file"
	}
	b.WriteString(fmt.Sprintf(" %d %s changed", len(entries), fileWord))
	switch {
	case totalIns == 0 && totalDel == 0:
		b.WriteString(fmt.Sprintf(", %d insertions(+), %d deletions(-)", 0, 0))
	case totalIns == 0:
		dw := "deletion"
		if totalDel != 1 {
			dw = "deletions"
		}
		b.WriteString(fmt.Sprintf(", %d %s(-)", totalDel, dw))
	case totalDel == 0:
		iw := "insertion"
		if totalIns != 1 {
			iw = "insertions"
		}
		b.WriteString(fmt.Sprintf(", %d %s(+)", totalIns, iw))
	default:
		iw := "insertion"
		if totalIns != 1 {
			iw = "insertions"
		}
		dw := "deletion"
		if totalDel != 1 {
			dw = "deletions"
		}
		b.WriteString(fmt.Sprintf(", %d %s(+), %d %s(-)", totalIns, iw, totalDel, dw))
	}
	b.WriteByte('\n')
	return b.String(), nil
}

// diffStatCached renders `git diff --cached --stat [REV] [-- paths]`
// by diffing the index against the base tree (HEAD's when rev is empty).
func diffStatCached(repo *gogit.Repository, rev string, paths []string, noRenames bool, diffFilter string) (string, error) {
	base := &object.Tree{}
	revResolved := rev
	if revResolved == "" {
		revResolved = "HEAD"
		if _, err := repo.Reference(plumbing.HEAD, true); err != nil {
			revResolved = ""
		}
	}
	if revResolved != "" {
		h, err := repo.ResolveRevision(plumbing.Revision(revResolved))
		if err != nil {
			return "", ErrUnsupported
		}
		c, err := repo.CommitObject(*h)
		if err != nil {
			return "", ErrUnsupported
		}
		if base, err = c.Tree(); err != nil {
			return "", ErrUnsupported
		}
	}
	idxTree, err := indexTree(repo)
	if err != nil {
		return "", ErrUnsupported
	}
	changes, err := object.DiffTree(base, idxTree)
	if err != nil {
		return "", ErrUnsupported
	}
	if !noRenames {
		if renamed, err := treeRenames(base, idxTree); err != nil || renamed {
			return "", ErrUnsupported
		}
	}
	if len(paths) > 0 {
		kept := changes[:0:0]
		for _, c := range changes {
			name := c.To.Name
			if name == "" {
				name = c.From.Name
			}
			for _, p := range paths {
				if name == p || strings.HasPrefix(name, strings.TrimSuffix(p, "/")+"/") {
					kept = append(kept, c)
					break
				}
			}
		}
		changes = kept
	}
	if len(changes) == 0 {
		return "", nil
	}
	if diffFilter != "" {
		kept := changes[:0:0]
		for _, c := range changes {
			letter := diffChangeLetter(*c)
			if diffFilterKeep(diffFilter, letter) {
				kept = append(kept, c)
			}
		}
		changes = kept
		if len(changes) == 0 {
			return "", nil
		}
	}
	for _, c := range changes {
		if c.From.TreeEntry.Mode == filemode.Submodule || c.To.TreeEntry.Mode == filemode.Submodule {
			return "", ErrUnsupported
		}
		if c.From.Name != "" && c.To.Name != "" && entryTypeClass(c.From.TreeEntry.Mode) != entryTypeClass(c.To.TreeEntry.Mode) {
			return "", ErrUnsupported
		}
	}
	if wt, err := repo.Worktree(); err == nil {
		if diffDriversConfigured(wt.Filesystem.Root(), changes) {
			return "", ErrUnsupported
		}
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return "", err
	}
	entries := make([]diffStatEntry, 0, len(changes))
	for _, c := range changes {
		name := c.To.Name
		if name == "" {
			name = c.From.Name
		}
		fromStr, err := changeSideContent(c.From)
		if err != nil {
			return "", ErrUnsupported
		}
		toStr, err := changeSideContent(c.To)
		if err != nil {
			return "", ErrUnsupported
		}
		if gatherCRLFStats([]byte(fromStr)).binary() || gatherCRLFStats([]byte(toStr)).binary() {
			entries = append(entries, diffStatEntry{
				path: name, isBinary: true,
				oldSize: int64(len(fromStr)), newSize: int64(len(toStr)),
			})
			continue
		}
		la, lb := diffSplitLines(fromStr), diffSplitLines(toStr)
		ld := newLineDiff(la, lb, indent)
		if ld.declined {
			return "", ErrUnsupported
		}
		ins, dels := 0, 0
		for _, v := range ld.cb {
			if v {
				ins++
			}
		}
		for _, v := range ld.ca {
			if v {
				dels++
			}
		}
		entries = append(entries, diffStatEntry{
			path: name, total: ins + dels, ins: ins, del: dels,
		})
	}
	return renderStat(entries)
}

func diffChangeLetter(c object.Change) byte {
	switch {
	case c.From.Name == "" && c.To.Name != "":
		return 'A'
	case c.To.Name == "" && c.From.Name != "":
		return 'D'
	default:
		if entryTypeClass(c.From.TreeEntry.Mode) != entryTypeClass(c.To.TreeEntry.Mode) {
			return 'T'
		}
		return 'M'
	}
}

// diffStatWorktree renders `git diff --stat [-- paths]` (worktree vs index).
func diffStatWorktree(repo *gogit.Repository, wt *gogit.Worktree, ps *porcelainState, paths []string, diffFilter string, noRenames bool) (string, error) {
	// Collect the non-empty worktree column, honoring paths and filter.
	var kept []string
	for _, path := range ps.sortedTracked() {
		if len(paths) > 0 && !containsPath(paths, path) {
			continue
		}
		c := ps.tracked[path][1]
		switch c {
		case ' ':
			continue
		case 'm', '?':
			c = 'M'
		}
		if !diffFilterKeep(diffFilter, c) {
			continue
		}
		kept = append(kept, path)
	}
	if len(kept) == 0 {
		return "", nil
	}
	// Submodule and typechange decline like the patch renderer.
	idxMap := map[string]*index.Entry{}
	for _, e := range ps.idx.Entries {
		idxMap[e.Name] = e
	}
	for _, path := range kept {
		if e, ok := idxMap[path]; ok && e.Mode == filemode.Submodule {
			return "", ErrUnsupported
		}
		if ps.tracked[path][1] == 'T' {
			return "", ErrUnsupported
		}
		if e, ok := idxMap[path]; ok {
			// worktree typechange detection via symlink check is in ps.
			if worktreeTypeChanged(wt.Filesystem.Root(), e) {
				return "", ErrUnsupported
			}
		}
	}
	// Diff drivers check on the changed paths.
	{
		pseudo := make(object.Changes, len(kept))
		for i, p := range kept {
			pseudo[i] = &object.Change{From: object.ChangeEntry{Name: p}, To: object.ChangeEntry{Name: p}}
		}
		if diffDriversConfigured(wt.Filesystem.Root(), pseudo) {
			return "", ErrUnsupported
		}
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return "", err
	}
	root := wt.Filesystem.Root()
	autocrlf := coreAutoCRLF(repo) == "true" || coreAutoCRLF(repo) == "input"
	entries := make([]diffStatEntry, 0, len(kept))
	for _, path := range kept {
		idxE, inIdx := idxMap[path]
		var fromStr string
		var fromHash plumbing.Hash
		if inIdx {
			fromHash = idxE.Hash
			b, err := blobString(repo, fromHash)
			if err != nil {
				return "", ErrUnsupported
			}
			fromStr = b
		}
		// Worktree side: read the file (missing means deleted).
		full := filepath.Join(root, filepath.FromSlash(path))
		raw, rerr := os.ReadFile(full)
		toStr := ""
		toExists := true
		if rerr != nil {
			if !os.IsNotExist(rerr) {
				return "", ErrUnsupported
			}
			toExists = false
		} else {
			if autocrlf && inIdx {
				if conv, ok := toGit(raw, blobHasCR(repo, fromHash)); ok {
					raw = conv
				}
			}
			toStr = string(raw)
		}
		if gatherCRLFStats([]byte(fromStr)).binary() || (toExists && gatherCRLFStats([]byte(toStr)).binary()) {
			var newSize int64
			if toExists {
				newSize = int64(len(toStr))
			}
			entries = append(entries, diffStatEntry{
				path: path, isBinary: true,
				oldSize: int64(len(fromStr)), newSize: newSize,
			})
			continue
		}
		la, lb := diffSplitLines(fromStr), diffSplitLines(toStr)
		ld := newLineDiff(la, lb, indent)
		if ld.declined {
			return "", ErrUnsupported
		}
		ins, dels := 0, 0
		for _, v := range ld.cb {
			if v {
				ins++
			}
		}
		for _, v := range ld.ca {
			if v {
				dels++
			}
		}
		entries = append(entries, diffStatEntry{
			path: path, total: ins + dels, ins: ins, del: dels,
		})
	}
	return renderStat(entries)
}

func containsPath(list []string, p string) bool {
	for _, q := range list {
		if p == q {
			return true
		}
	}
	return false
}

func blobString(repo *gogit.Repository, h plumbing.Hash) (string, error) {
	if h.IsZero() {
		return "", nil
	}
	b, err := repo.BlobObject(h)
	if err != nil {
		return "", err
	}
	r, err := b.Reader()
	if err != nil {
		return "", err
	}
	defer r.Close()
	var sb strings.Builder
	buf := make([]byte, 8192)
	for {
		n, rerr := r.Read(buf)
		sb.Write(buf[:n])
		if rerr != nil {
			break
		}
	}
	return sb.String(), nil
}
