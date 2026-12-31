package git

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitattributes"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/memory"
)

// diffStatEntry is one rendered `diff --stat` row.
type diffStatEntry struct {
	path        string
	renamed     bool
	isBinary    bool
	sameContent bool
	oldSize     int64
	newSize     int64
	total       int
	ins         int
	del         int
}

func (e diffStatEntry) displayPath() string {
	if e.renamed {
		return e.path
	}
	return quotePath(e.path, false)
}

// renderStat uses Git's default non-terminal width of 80 columns.
func renderStat(entries []diffStatEntry) (string, error) {
	if len(entries) == 0 {
		return "", nil
	}
	hasBinary := false
	for _, e := range entries {
		if e.isBinary {
			hasBinary = true
		}
	}

	// Display names use host quoting (core.quotePath on by default).
	displays := make([]string, len(entries))
	nameWidth := 0
	for i, e := range entries {
		d := e.displayPath()
		displays[i] = d
		if len(d) > nameWidth {
			nameWidth = len(d)
		}
	}
	countWidth := 0
	if hasBinary {
		countWidth = len("Bin")
	}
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
	// Leave room for the separators, count and graph. When both name
	// and graph are long, the name may use five eighths of the width.
	const width = 80
	available := width - countWidth - 6
	if nameWidth+maxTotal > available {
		// Git's width for a size row beside a scaled graph is not
		// reproduced; a confined read prefers a readable answer to none.
		if hasBinary && !confinedRead() {
			return "", ErrUnsupported
		}
		nameWidth = min(nameWidth, max(width*5/8, available-maxTotal))
	}
	graphWidth := available - nameWidth
	scale := func(n int) int {
		if n == 0 || maxTotal <= graphWidth {
			return n
		}
		return 1 + n*(graphWidth-1)/maxTotal
	}
	var b strings.Builder
	totalIns, totalDel := 0, 0
	for i, e := range entries {
		display := displays[i]
		if e.isBinary {
			if e.sameContent {
				fmt.Fprintf(&b, " %-*s | Bin\n", nameWidth, display)
				continue
			}
			if nameWidth+len(fmt.Sprintf(" Bin %d -> %d bytes", e.oldSize, e.newSize))+4 > width && !confinedRead() {
				return "", ErrUnsupported
			}
			fmt.Fprintf(&b, " %-*s | Bin %d -> %d bytes\n", nameWidth, display, e.oldSize, e.newSize)
			continue
		}
		if len(display) > nameWidth {
			suffix := display[len(display)-nameWidth+3:]
			if slash := strings.IndexByte(suffix, '/'); slash >= 0 {
				suffix = suffix[slash:]
			}
			display = "..." + suffix
		}
		totalIns += e.ins
		totalDel += e.del
		if e.total == 0 {
			fmt.Fprintf(&b, " %-*s | %*d\n", nameWidth, display, countWidth, e.total)
		} else {
			// Round the smaller side first and give the rest of the bar to the larger side.
			total := scale(e.total)
			if e.ins > 0 && e.del > 0 {
				total = max(2, total)
			}
			plus, minus := scale(e.ins), scale(e.del)
			if e.ins < e.del {
				minus = total - plus
			} else {
				plus = total - minus
			}
			graph := strings.Repeat("+", plus) + strings.Repeat("-", minus)
			fmt.Fprintf(&b, " %-*s | %*d %s\n", nameWidth, display, countWidth, e.total, graph)
		}
	}
	b.WriteString(renderShortStat(len(entries), totalIns, totalDel))
	return b.String(), nil
}

func renderShortStat(files, totalIns, totalDel int) string {
	var b strings.Builder
	// Summary: " N file(s) changed[, M insertion(s)(+)][, K deletion(s)(-)]"
	// A zero side is omitted unless both are zero.
	fileWord := "files"
	if files == 1 {
		fileWord = "file"
	}
	b.WriteString(fmt.Sprintf(" %d %s changed", files, fileWord))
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
	return b.String()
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
	return diffStatTrees(repo, base, idxTree, paths, noRenames, diffFilter)
}

func diffStatRevisions(repo *gogit.Repository, revs []plumbing.Hash, paths []string, noRenames bool, diffFilter string) (string, error) {
	trees := make([]*object.Tree, 0, 2)
	for _, rev := range revs {
		tree, err := resolveTree(repo, rev)
		if err != nil {
			return "", ErrUnsupported
		}
		trees = append(trees, tree)
	}
	if len(trees) == 1 {
		tree, err := trackedWorktreeTree(repo, nil, nil)
		if err != nil {
			return "", err
		}
		trees = append(trees, tree)
	}
	return diffStatTrees(repo, trees[0], trees[1], paths, noRenames, diffFilter)
}

// diffNameOnlyRevisions is `diff --name-only A [B]`: the changed paths
// between two revisions (one revision: against the tracked worktree),
// sorted, one per line. Rename pairing is host git's (it prints only the
// new name), so a tree pair with a rename stays loud unless --no-renames.
func diffNameOnlyRevisions(repo *gogit.Repository, revs []plumbing.Hash, paths, excludes []string, noRenames, nul, nameStatus bool, diffFilter string) (string, error) {
	trees := make([]*object.Tree, 0, 2)
	for _, rev := range revs {
		tree, err := resolveTree(repo, rev)
		if err != nil {
			return "", ErrUnsupported
		}
		trees = append(trees, tree)
	}
	if len(trees) == 1 {
		tree, err := trackedWorktreeTree(repo, nil, nil)
		if err != nil {
			return "", err
		}
		trees = append(trees, tree)
	}
	return diffTreeNames(trees[0], trees[1], nil, paths, excludes, noRenames, nul, nameStatus, diffFilter)
}
func diffTreeNames(base, target *object.Tree, unmerged map[string]bool, paths, excludes []string, noRenames, nul, nameStatus bool, diffFilter string) (string, error) {
	changes, err := comparisonChanges(base, target, noRenames, paths)
	if err != nil {
		return "", err
	}
	renamed := map[string]string{}
	scores := map[string]int{}
	letters := map[string]byte{}
	var names []string
	for _, c := range changes {
		name := c.To.Name
		if name == "" {
			name = c.From.Name
		}
		letters[name] = diffChangeLetter(*c)
		if isRename(c) {
			letters[name] = 'R'
			renamed[name] = c.From.Name
			score, e := similarity(c)
			if e != nil {
				return "", e
			}
			scores[name] = score
		}
	}
	for name := range unmerged {
		letters[name] = 'U'
	}
	for name, letter := range letters {
		if len(paths) > 0 && !slices.ContainsFunc(paths, func(p string) bool {
			return name == p || strings.HasPrefix(name, strings.TrimSuffix(p, "/")+"/")
		}) {
			continue
		}
		if len(excludes) > 0 && pathspecMatch(excludes, name) {
			continue
		}
		if diffFilter != "" && !diffFilterKeep(diffFilter, letter) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		if nameStatus {
			b.WriteByte(letters[n])
			if old, ok := renamed[n]; ok {
				fmt.Fprintf(&b, "%03d", scores[n])
				if nul {
					b.WriteByte(0)
					b.WriteString(old)
				} else {
					b.WriteByte('\t')
					b.WriteString(quotePath(old, false))
				}
			}
			if nul {
				b.WriteByte(0)
			} else {
				b.WriteByte('\t')
			}
		}
		b.WriteString(diffNameLine(n, nul))
	}
	return b.String(), nil
}

// Start with the index and overlay only tracked worktree changes in memory.
// Untracked files (including a recreated staged deletion) stay out of the diff.
func trackedWorktreeTree(repo *gogit.Repository, filter *stageConversion, paths []string) (*object.Tree, error) {
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	ps, err := loadPorcelainState(repo, wt)
	if err != nil || (ps.unsupported != "" && ps.unsupported != unsupportedRenames) {
		return nil, ErrUnsupported
	}
	return worktreeTree(repo, wt, ps, filter, paths)
}

func worktreeTree(repo *gogit.Repository, wt *gogit.Worktree, ps *porcelainState, filter *stageConversion, paths []string) (*object.Tree, error) {
	ov := &overlayStorer{EncodedObjectStorer: repo.Storer, mem: memory.NewStorage()}
	entries := make([]*index.Entry, 0, len(ps.idx.Entries))
	if filter == nil {
		filter = newStageConversion(nil, repo, wt.Filesystem.Root(), wt.Filesystem.Root())
		filter.mode = "false"
	}
	fileMode := coreFileMode(repo)
	var loaded int64 // file content a confined read has taken from the work tree
	for _, e := range ps.idx.Entries {
		switch ps.tracked[e.Name][1] {
		case 'D':
			continue
		case 0, ' ':
			entries = append(entries, e)
			continue
		}
		if e.Mode == filemode.Submodule {
			return nil, ErrUnsupported
		}
		path := filepath.Join(wt.Filesystem.Root(), filepath.FromSlash(e.Name))
		if !confinedWorkFile(path) {
			continue // behind a link that leaves the workspace: missing
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, ErrUnsupported
		}
		mode, err := filemode.NewFromOSFileMode(info.Mode())
		if err != nil {
			return nil, ErrUnsupported
		}
		var data []byte
		switch mode {
		case filemode.Symlink:
			target, err := os.Readlink(path)
			if err != nil {
				return nil, ErrUnsupported
			}
			data = []byte(target)
		case filemode.Regular, filemode.Executable:
			// A confined read leaves a file unread when it is not asked
			// for, too large, or more than the answer may still load. The
			// stand-in keeps the change visible; the patch says why.
			if asked := len(paths) == 0 || pathspecMatch(paths, e.Name); confinedRead() && (!asked || loaded+info.Size() > confinedReadLimit) {
				hash, err := withholdBlob(ov, e.Name, info.Size())
				if err != nil {
					return nil, err
				}
				if !fileMode && entryTypeClass(e.Mode) == 1 {
					mode = e.Mode
				}
				entries = append(entries, &index.Entry{Name: e.Name, Mode: mode, Hash: hash})
				continue
			}
			loaded += info.Size()
			data, err = os.ReadFile(path)
			if err != nil {
				return nil, ErrUnsupported
			}
			if len(paths) == 0 || pathspecMatch(paths, e.Name) {
				data, err = filter.convert(e.Name, data, e.Hash)
				if err != nil {
					return nil, err
				}
			} else {
				data = filter.toGit(e.Name, data, e.Hash)
			}
			if !fileMode && entryTypeClass(e.Mode) == 1 {
				mode = e.Mode
			}
		default:
			return nil, ErrUnsupported
		}
		blob := &plumbing.MemoryObject{}
		blob.SetType(plumbing.BlobObject)
		if _, err := blob.Write(data); err != nil {
			return nil, err
		}
		hash, err := ov.SetEncodedObject(blob)
		if err != nil {
			return nil, err
		}
		entries = append(entries, &index.Entry{Name: e.Name, Mode: mode, Hash: hash})
	}
	return entriesTree(ov, entries)
}

func diffStatTrees(repo *gogit.Repository, base, target *object.Tree, paths []string, noRenames bool, diffFilter string) (string, error) {
	entries, err := treeStatEntries(repo, base, target, paths, noRenames, diffFilter)
	if err != nil {
		return "", err
	}
	return renderStat(entries)
}

func treeStatEntries(repo *gogit.Repository, base, target *object.Tree, paths []string, noRenames bool, diffFilter string) ([]diffStatEntry, error) {
	changes, err := comparisonChanges(base, target, noRenames, paths)
	if err != nil {
		return nil, err
	}
	if len(paths) > 0 {
		kept := changes[:0:0]
		for _, c := range changes {
			name := c.To.Name
			if name == "" {
				name = c.From.Name
			}
			if statusMatches(paths, name) {
				kept = append(kept, c)
			}
		}
		changes = kept
	}
	if len(changes) == 0 {
		return nil, nil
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
			return nil, nil
		}
	}
	for _, c := range changes {
		if c.From.TreeEntry.Mode == filemode.Submodule || c.To.TreeEntry.Mode == filemode.Submodule {
			return nil, ErrUnsupported
		}
		if c.From.Name != "" && c.To.Name != "" && entryTypeClass(c.From.TreeEntry.Mode) != entryTypeClass(c.To.TreeEntry.Mode) {
			return nil, ErrUnsupported
		}
	}
	var filter *eolFilter
	if wt, err := repo.Worktree(); err == nil {
		filter = newEOLFilter(repo, wt.Filesystem.Root())
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return nil, err
	}
	entries := make([]diffStatEntry, 0, len(changes))
	for _, c := range changes {
		name := c.To.Name
		if name == "" {
			name = c.From.Name
		}
		if isRename(c) {
			name = renameDisplay(c.From.Name, c.To.Name)
			if c.From.TreeEntry.Hash == c.To.TreeEntry.Hash {
				entries = append(entries, diffStatEntry{path: name, renamed: true})
				continue
			}
		}
		// Content a confined read does not load is counted the way git counts
		// a file it does not diff: by its two sizes.
		uncounted := func(from, to int64) {
			entries = append(entries, diffStatEntry{path: name, renamed: isRename(c), isBinary: true, oldSize: from, newSize: to})
		}
		if from, to, withheld, err := confinedWithheld(c); err != nil {
			return nil, ErrUnsupported
		} else if withheld {
			uncounted(from, to)
			continue
		}
		fromStr, err := changeSideContent(c.From)
		if err != nil {
			return nil, ErrUnsupported
		}
		toStr, err := changeSideContent(c.To)
		if err != nil {
			return nil, ErrUnsupported
		}
		if confinedRead() && strings.Count(fromStr, "\n")+strings.Count(toStr, "\n") > confinedLineLimit {
			uncounted(int64(len(fromStr)), int64(len(toStr)))
			continue
		}
		var attr gitattributes.Attribute
		if filter != nil {
			filter.visitAttrs(name, func(a gitattributes.Attribute) {
				if a.Name() == "diff" {
					attr = a
				}
			})
		}
		if valueOf(attr) != "" {
			return nil, ErrUnsupported
		}
		if attr != nil && attr.IsUnset() || (attr == nil || attr.IsUnspecified()) &&
			(gatherCRLFStats([]byte(fromStr)).binary() || gatherCRLFStats([]byte(toStr)).binary()) {
			entries = append(entries, diffStatEntry{
				path: name, renamed: isRename(c), isBinary: true,
				sameContent: c.From.Name != "" && c.To.Name != "" && c.From.TreeEntry.Hash == c.To.TreeEntry.Hash,
				oldSize:     int64(len(fromStr)), newSize: int64(len(toStr)),
			})
			continue
		}
		la, lb := diffSplitLines(fromStr), diffSplitLines(toStr)
		ld := newLineDiff(la, lb, indent)
		if ld.declined && confinedRead() {
			uncounted(int64(len(fromStr)), int64(len(toStr)))
			continue
		}
		if ld.declined {
			return nil, ErrUnsupported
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
			path: name, renamed: isRename(c), total: ins + dels, ins: ins, del: dels,
		})
	}
	return entries, nil
}

func diffChangeLetter(c object.Change) byte {
	switch {
	case isRename(&c):
		return 'R'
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
func diffStatWorktree(repo *gogit.Repository, wt *gogit.Worktree, ps *porcelainState, paths []string, diffFilter string, noRenames bool, filter *stageConversion) (string, error) {
	// Collect the non-empty worktree column, honoring paths and filter.
	var kept []string
	for _, path := range ps.sortedTracked() {
		if len(paths) > 0 && !pathspecMatch(paths, path) {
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
	linksOff := linksDisabled(repo)
	for _, path := range kept {
		if e, ok := idxMap[path]; ok && e.Mode == filemode.Submodule {
			return "", ErrUnsupported
		}
		if ps.tracked[path][1] == 'T' {
			return "", ErrUnsupported
		}
		if e, ok := idxMap[path]; ok {
			// worktree typechange detection via symlink check is in ps.
			if worktreeTypeChanged(wt.Filesystem.Root(), e, linksOff) {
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

	entries := make([]diffStatEntry, 0, len(kept))
	for _, path := range kept {
		idxE, inIdx := idxMap[path]
		var fromStr string
		var fromHash plumbing.Hash
		if confinedRead() {
			var from, to int64
			if inIdx {
				if from, err = repo.Storer.EncodedObjectSize(idxE.Hash); err != nil {
					return "", ErrUnsupported
				}
			}
			if full := filepath.Join(root, filepath.FromSlash(path)); ps.tracked[path][1] != 'D' && confinedWorkFile(full) {
				if info, e := os.Lstat(full); e == nil {
					to = info.Size()
				}
			}
			if from > confinedReadLimit || to > confinedReadLimit {
				entries = append(entries, diffStatEntry{path: path, isBinary: true, oldSize: from, newSize: to})
				continue
			}
		}
		if inIdx {
			fromHash = idxE.Hash
			b, err := blobString(repo, fromHash)
			if err != nil {
				return "", ErrUnsupported
			}
			fromStr = b
		}
		// Worktree side: read the file (missing means deleted). A file the
		// status holds for deleted is not read: it may lie behind a folder
		// that became a link. A link is read as its own text.
		full := filepath.Join(root, filepath.FromSlash(path))
		raw, isLink, rerr := []byte(nil), false, error(os.ErrNotExist)
		if ps.tracked[path][1] != 'D' && confinedWorkFile(full) {
			raw, isLink, rerr = readWorkFile(full)
		}
		toStr := ""
		toExists := true
		if rerr != nil {
			if !os.IsNotExist(rerr) {
				return "", ErrUnsupported
			}
			toExists = false
		} else {
			if inIdx && !isLink {
				raw, err = filter.convert(path, raw, fromHash)
				if err != nil {
					return "", err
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
		if confinedRead() && len(la)+len(lb) > confinedLineLimit {
			entries = append(entries, diffStatEntry{path: path, isBinary: true, oldSize: int64(len(fromStr)), newSize: int64(len(toStr))})
			continue
		}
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

// readWorkFile reads a work tree file as the index would hold it: a link
// gives the text of the link, never the file it names.
func readWorkFile(full string) (data []byte, isLink bool, err error) {
	info, err := os.Lstat(full)
	if err != nil {
		return nil, false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(full)
		return []byte(filepath.ToSlash(target)), true, err
	}
	data, err = os.ReadFile(full)
	return data, false, err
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

func renameDisplay(from, to string) string {
	return renameDisplayQuoted(from, to, true)
}

func renameDisplayQuoted(from, to string, quoteHighBytes bool) string {
	qFrom, qTo := quoteStatusPath(from, false, quoteHighBytes), quoteStatusPath(to, false, quoteHighBytes)
	if qFrom != from || qTo != to {
		return qFrom + " => " + qTo
	}
	a, b := strings.Split(from, "/"), strings.Split(to, "/")
	i := 0
	for i < len(a)-1 && i < len(b)-1 && a[i] == b[i] {
		i++
	}
	keep := 1
	if i > 0 {
		keep = 0
	}
	j := 0
	for j < len(a)-i-keep && j < len(b)-i-keep && a[len(a)-1-j] == b[len(b)-1-j] {
		j++
	}
	if i == 0 && j == 0 {
		return from + " => " + to
	}
	middle := "{" + strings.Join(a[i:len(a)-j], "/") + " => " + strings.Join(b[i:len(b)-j], "/") + "}"
	return strings.Join(append(append(slices.Clone(a[:i]), middle), a[len(a)-j:]...), "/")
}
