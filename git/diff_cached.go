package git

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/storage/memory"
)

// indexTree materialises the staged index as a tree object (what
// `git write-tree` does) so it can be diffed against another tree with
// the same machinery as two commits. The trees live in an in-memory
// overlay over the repository's objects, so a read verb (status,
// diff --cached) never writes into the repository.
func indexTree(repo *gogit.Repository) (*object.Tree, error) {
	return diffIndexTree(repo, nil)
}

// Missing intent-to-add files appear as deletions of empty blobs in an
// unstaged patch. The staged tree still excludes all intent entries.
func diffIndexTree(repo *gogit.Repository, ps *porcelainState) (*object.Tree, error) {
	ov := &overlayStorer{EncodedObjectStorer: repo.Storer, mem: memory.NewStorage()}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	entries := make([]*index.Entry, 0, len(idx.Entries))
	for _, e := range idx.Entries {
		if !e.IntentToAdd || ps != nil && ps.tracked[e.Name][1] == 'D' {
			entries = append(entries, e)
		}
	}
	return entriesTree(ov, entries)
}

func cachedNameStatus(repo *gogit.Repository, base *object.Tree, paths []string, noRenames, nul bool, filter string) (string, error) {
	idx, err := repo.Storer.Index()
	if err != nil {
		return "", err
	}
	var entries []*index.Entry
	unmerged := make(map[string]bool)
	for _, entry := range idx.Entries {
		if entry.Stage != 0 {
			unmerged[entry.Name] = true
		} else if !entry.IntentToAdd {
			entries = append(entries, entry)
		}
	}
	ov := &overlayStorer{EncodedObjectStorer: repo.Storer, mem: memory.NewStorage()}
	target, err := entriesTree(ov, entries)
	if err != nil {
		return "", err
	}
	return diffTreeNames(base, target, unmerged, paths, nil, noRenames, nul, true, filter)
}

func entriesTree(ov *overlayStorer, entries []*index.Entry) (*object.Tree, error) {
	type node struct {
		files map[string]object.TreeEntry
		dirs  map[string]*node
	}
	newNode := func() *node {
		return &node{files: map[string]object.TreeEntry{}, dirs: map[string]*node{}}
	}
	root := newNode()
	for _, e := range entries {
		if e.Stage != 0 {
			return nil, fmt.Errorf("unmerged index entry %s", e.Name)
		}
		parts := strings.Split(e.Name, "/")
		n := root
		for _, p := range parts[:len(parts)-1] {
			child, ok := n.dirs[p]
			if !ok {
				child = newNode()
				n.dirs[p] = child
			}
			n = child
		}
		base := parts[len(parts)-1]
		n.files[base] = object.TreeEntry{Name: base, Mode: e.Mode, Hash: e.Hash}
	}

	var write func(n *node) (plumbing.Hash, error)
	write = func(n *node) (plumbing.Hash, error) {
		entries := make([]object.TreeEntry, 0, len(n.files)+len(n.dirs))
		for _, f := range n.files {
			entries = append(entries, f)
		}
		for name, child := range n.dirs {
			h, err := write(child)
			if err != nil {
				return plumbing.ZeroHash, err
			}
			entries = append(entries, object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: h})
		}
		// Git tree order compares names as if directories ended in "/".
		key := func(e object.TreeEntry) string {
			if e.Mode == filemode.Dir {
				return e.Name + "/"
			}
			return e.Name
		}
		sort.Slice(entries, func(i, j int) bool { return key(entries[i]) < key(entries[j]) })
		t := &object.Tree{Entries: entries}
		eo := ov.NewEncodedObject()
		if err := t.Encode(eo); err != nil {
			return plumbing.ZeroHash, err
		}
		return ov.SetEncodedObject(eo)
	}
	h, err := write(root)
	if err != nil {
		return nil, err
	}
	return object.GetTree(ov, h)
}

// overlayStorer reads through to the repository's objects and keeps
// writes in memory.
type overlayStorer struct {
	storer.EncodedObjectStorer
	mem *memory.Storage
}

func (o *overlayStorer) NewEncodedObject() plumbing.EncodedObject { return o.mem.NewEncodedObject() }

func (o *overlayStorer) SetEncodedObject(obj plumbing.EncodedObject) (plumbing.Hash, error) {
	return o.mem.SetEncodedObject(obj)
}

func (o *overlayStorer) EncodedObject(t plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	if obj, err := o.mem.EncodedObject(t, h); err == nil {
		return obj, nil
	}
	return o.EncodedObjectStorer.EncodedObject(t, h)
}

func (o *overlayStorer) EncodedObjectSize(h plumbing.Hash) (int64, error) {
	if size, err := o.mem.EncodedObjectSize(h); err == nil {
		return size, nil
	}
	return o.EncodedObjectStorer.EncodedObjectSize(h)
}

func (o *overlayStorer) HasEncodedObject(h plumbing.Hash) error {
	if o.mem.HasEncodedObject(h) == nil {
		return nil
	}
	return o.EncodedObjectStorer.HasEncodedObject(h)
}

// stagedRenames reports whether host git would pair any staged deletion
// with a staged addition (diff.renames on, 50% similarity): a shape the
// native renderers do not draw, so they decline.
func stagedRenames(repo *gogit.Repository, base *object.Tree) (bool, error) {
	idxTree, err := indexTree(repo)
	if err != nil {
		return false, err
	}
	return treeRenames(base, idxTree)
}

// treeRenames reports whether host git's rename detection (50%
// similarity) pairs any deletion in base→target with an addition.
func treeRenames(base, target *object.Tree) (bool, error) {
	if base == nil {
		base = &object.Tree{}
	}
	changes, err := object.DiffTreeWithOptions(context.Background(), base, target,
		&object.DiffTreeOptions{DetectRenames: true, RenameScore: 50})
	if err != nil {
		return false, err
	}
	for _, c := range changes {
		if c.From.Name != "" && c.To.Name != "" && c.From.Name != c.To.Name {
			return true, nil
		}
	}
	return false, nil
}

// emptyBlobHash is the id of the zero-byte blob (`git hash-object /dev/null`).
var emptyBlobHash = plumbing.NewHash("e69de29bb2d1d6434b8b29ae775ad8c2e48c5391")

var indexLineRE = regexp.MustCompile(`(?m)^index ([0-9a-f]{40})\.\.([0-9a-f]{40})`)

// stagedPatch renders `git diff --cached [REV] [-- paths]`: the index
// against REV's tree (HEAD's when rev is empty; an unborn HEAD diffs
// against the empty tree). A binary file in the patch returns
// ErrUnsupported — go-git cannot emit `GIT binary patch` hunks, and a
// "Binary files differ" stub is not appliable, so the caller must fall
// back to a host git rather than hand back a patch that silently drops
// the change.
func stagedPatch(repo *gogit.Repository, rev string, paths []string, noRenames bool) (string, error) {
	base := &object.Tree{}
	if rev == "" {
		rev = "HEAD"
		if _, err := repo.Reference(plumbing.HEAD, true); err != nil {
			rev = ""
		}
	}
	if rev != "" {
		h, err := repo.ResolveRevision(plumbing.Revision(rev))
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
	return renderTreePatch(repo, base, idxTree, paths, noRenames)
}

func renderTreePatch(repo *gogit.Repository, base, target *object.Tree, paths []string, noRenames bool) (string, error) {
	return renderTreePatchConfigured(repo, base, target, paths, noRenames, patchOptions{contextLines: 3})
}

var diffWhitespace = strings.NewReplacer(" ", "", "\t", "", "\v", "", "\r", "", "\f", "", "\n", "")

type patchOptions struct {
	contextLines int
	ignoreSpace  bool
}

func renderTreePatchConfigured(repo *gogit.Repository, base, target *object.Tree, paths []string, noRenames bool, opts patchOptions) (string, error) {
	abbr, err := newAbbreviator(repo)
	if err != nil {
		return "", ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return "", ErrUnsupported
	}
	indent, err := diffIndentHeuristic(repo)
	if err != nil {
		return "", err
	}
	return treePatchConfigured(wt.Filesystem.Root(), base, target, paths, noRenames, indent, abbr, opts)
}

// diffIndentHeuristic reads the configuration that shapes hunks:
// diff.indentHeuristic (default on) is honored, and any diff.algorithm
// other than git's default Myers declines (ErrUnsupported) — the
// patience, histogram and minimal searches are not reproduced.
func diffIndentHeuristic(repo *gogit.Repository) (bool, error) {
	if v, ok := configValue(repo, "diff", "algorithm"); ok {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "myers", "default":
		default:
			return false, ErrUnsupported
		}
	}
	v, ok := configValue(repo, "diff", "indentHeuristic")
	if !ok {
		return true, nil
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "true", "yes", "on", "1":
		return true, nil
	case "false", "no", "off", "0":
		return false, nil
	}
	return false, ErrUnsupported
}

// treePatch renders `git diff base target` the way host git prints it
// (abbreviated index ids, header-only empty files, TAB after spaced
// names), declining (ErrUnsupported) on what it cannot match: binary
// hunks, C-quoted names, and — unless noRenames — any pair host git's
// rename detection would join.
func treePatch(root string, base, target *object.Tree, paths []string, noRenames, indent bool, abbr *abbreviator) (string, error) {
	return treePatchConfigured(root, base, target, paths, noRenames, indent, abbr, patchOptions{contextLines: 3})
}
func treePatchConfigured(root string, base, target *object.Tree, paths []string, noRenames, indent bool, abbr *abbreviator, opts patchOptions) (string, error) {
	changes, err := comparisonChanges(base, target, noRenames, paths)
	if err != nil {
		return "", err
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
	guard, changes, err := confinedAdmit(changes)
	if err != nil {
		return "", ErrUnsupported
	}
	if len(changes) == 0 {
		return guard.wrap(""), nil
	}
	for _, c := range changes {
		// A gitlink change renders as "Subproject commit" lines; host git's.
		if c.From.TreeEntry.Mode == filemode.Submodule || c.To.TreeEntry.Mode == filemode.Submodule {
			return "", ErrUnsupported
		}
		// Host git splits a typechange (regular/executable <-> symlink) into
		// two diff blocks (delete old mode + add new mode); go-git emits one.
		if c.From.Name != "" && c.To.Name != "" && entryTypeClass(c.From.TreeEntry.Mode) != entryTypeClass(c.To.TreeEntry.Mode) {
			return "", ErrUnsupported
		}
		// git C-quotes such names in every header line; go-git does not.
		if (quotePath(c.From.Name, false) != c.From.Name || quotePath(c.To.Name, false) != c.To.Name) && (c.From.Name != c.To.Name || quoteStatusPath(c.To.Name, false, false) != c.To.Name) {
			return "", ErrUnsupported
		}
	}
	patch, err := changes.Patch()
	if err != nil {
		return "", ErrUnsupported
	}
	// go-git calls any patch without chunks binary, so a zero-byte file
	// added or deleted gets a "Binary files ... differ" stub; git prints
	// that entry header-only (mode + index lines, no ---/+++ or hunk).
	var stubs []string
	for _, fp := range patch.FilePatches() {
		if !fp.IsBinary() {
			continue
		}
		from, to := fp.Files()
		switch {
		case from == nil && to != nil && to.Hash() == emptyBlobHash:
			stubs = append(stubs, "Binary files /dev/null and b/"+to.Path()+" differ\n")
		case to == nil && from != nil && from.Hash() == emptyBlobHash:
			stubs = append(stubs, "Binary files a/"+from.Path()+" and /dev/null differ\n")
		default:
			// The ordinary patch renderer emits Git's binary-files diagnostic.
		}
	}
	out := patch.String()
	for _, stub := range stubs {
		out = strings.Replace(out, stub, "", 1)
	}
	// git ends a ---/+++ name that holds a space with a TAB, so the
	// name's end stays unambiguous.
	// Only header lines (between "diff --git" and the first "@@") count.
	lines := strings.SplitAfter(out, "\n")
	inHeader := false
	for i, l := range lines {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			inHeader = true
		case strings.HasPrefix(l, "@@"):
			inHeader = false
		case inHeader && (strings.HasPrefix(l, "--- a/") || strings.HasPrefix(l, "+++ b/")) && strings.Contains(l[6:], " "):
			lines[i] = strings.TrimSuffix(l, "\n") + "\t\n"
		}
	}
	out = strings.Join(lines, "")
	// go-git prints full 40-char blob ids; git abbreviates them like any
	// object name (repository default length, unique prefix) — the null
	// id of an added/deleted side included.
	out = indexLineRE.ReplaceAllStringFunc(out, func(m string) string {
		sm := indexLineRE.FindStringSubmatch(m)
		return "index " + abbr.abbrev(plumbing.NewHash(sm[1]), 0) + ".." + abbr.abbrev(plumbing.NewHash(sm[2]), 0)
	})
	if diffDriversConfigured(root, changes) {
		return "", ErrUnsupported // a userdiff driver changes hunk headers
	}
	// Headers come from go-git (adjusted above); every file's hunks come
	// from lineDiff, which reproduces host git's edit script, hunk
	// placement and function context (linediff.go).
	blocks := splitFilePatches(out)
	if len(blocks) != len(changes) {
		return "", ErrUnsupported
	}
	var b strings.Builder
	for i, c := range changes {
		block := blocks[i]
		if name := c.To.Name; name != "" && quotePath(name, false) != name {
			quote, _, err := ConfigGet(root, "core.quotePath")
			if err != nil {
				return "", err
			}
			if !disabledStatusBool(quote) {
				old, new := "a/"+name, "b/"+name
				qo, qn := quotePath(old, false), quotePath(new, false)
				header, body, hasHunk := strings.Cut(block, "\n@@ ")
				lines := strings.Split(header, "\n")
				for j, line := range lines {
					switch line {
					case "diff --git " + old + " " + new:
						lines[j] = "diff --git " + qo + " " + qn
					case "--- " + old, "--- " + old + "\t":
						lines[j] = "--- " + qo + strings.TrimPrefix(line, "--- "+old)
					case "+++ " + new, "+++ " + new + "\t":
						lines[j] = "+++ " + qn + strings.TrimPrefix(line, "+++ "+new)
					case "Binary files " + old + " and " + new + " differ":
						lines[j] = "Binary files " + qo + " and " + qn + " differ"
					}
				}
				block = strings.Join(lines, "\n")
				if hasHunk {
					block += "\n@@ " + body
				}
			}
		}
		if isRename(c) {
			score, e := similarity(c)
			if e != nil {
				return "", e
			}
			block = strings.Replace(block, "\nrename from ", fmt.Sprintf("\nsimilarity index %d%%\nrename from ", score), 1)
		}
		at := strings.Index(block, "\n@@ ")
		if at < 0 {
			b.WriteString(block) // header-only entry (mode change, empty file)
			continue
		}
		from, err := changeSideContent(c.From)
		if err != nil {
			return "", ErrUnsupported
		}
		to, err := changeSideContent(c.To)
		if err != nil {
			return "", ErrUnsupported
		}
		la, lb := diffSplitLines(from), diffSplitLines(to)
		aKeys, bKeys := la, lb
		if opts.ignoreSpace {
			normalize := func(lines []string) []string {
				keys := make([]string, len(lines))
				for i, line := range lines {
					keys[i] = diffWhitespace.Replace(line)
				}
				return keys
			}
			aKeys, bKeys = normalize(la), normalize(lb)
		}
		ld := newLineDiff(aKeys, bKeys, indent)
		ld.la, ld.lb = la, lb
		if ld.declined && guard != nil {
			guard.note(cmp.Or(c.To.Name, c.From.Name), "too many changes to show from away")
			continue
		}
		if ld.declined {
			return "", ErrUnsupported // an expensive diff too large for the verified search model
		}
		hunks := ld.unified(opts.contextLines, funcNamer(la))
		if hunks != "" {
			b.WriteString(block[:at+1])
			b.WriteString(hunks)
		} else if isRename(c) || c.From.TreeEntry.Mode != c.To.TreeEntry.Mode {
			start, _, _ := strings.Cut(block, "\n--- ")
			b.WriteString(start + "\n")
		}
	}
	return guard.wrap(b.String()), nil
}

// splitFilePatches cuts a multi-file patch at its "diff --git" headers.
func splitFilePatches(p string) []string {
	var out []string
	for len(p) > 0 {
		next := strings.Index(p[1:], "\ndiff --git ")
		if next < 0 {
			out = append(out, p)
			break
		}
		out = append(out, p[:next+2])
		p = p[next+2:]
	}
	return out
}

// changeSideContent is one side's blob content ("" for a missing side).
func changeSideContent(e object.ChangeEntry) (string, error) {
	if e.Name == "" {
		return "", nil
	}
	if e.TreeEntry.Mode == filemode.Submodule {
		return "Subproject commit " + e.TreeEntry.Hash.String() + "\n", nil
	}
	f, err := e.Tree.TreeEntryFile(&e.TreeEntry)
	if err != nil {
		return "", err
	}
	return f.Contents()
}

func defFuncName(line string) (string, bool) {
	if line == "" {
		return "", false
	}
	c := line[0]
	if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '$') {
		return "", false
	}
	rec := line + "\n"
	if len(rec) > 80 {
		end := 80
		for end > 0 && !utf8.RuneStart(rec[end]) {
			end--
		}
		rec = rec[:end]
	}
	return strings.TrimRight(rec, " \t\n\v\f\r"), true
}

// diffDriversConfigured reports whether a gitattributes file that could
// apply to a changed path (the root's, an ancestor directory's, or
// $GIT_DIR/info/attributes) gives that path a diff or binary attribute.
func diffDriversConfigured(root string, changes object.Changes) bool {
	if root == "" {
		return true
	}
	files := map[string][]string{} // attributes file -> base names it can apply to
	info := ""
	if gitDir, err := resolveGitDir(root); err == nil {
		info = filepath.Join(gitDir, "info", "attributes")
	}
	for _, c := range changes {
		for _, name := range []string{c.From.Name, c.To.Name} {
			if name == "" {
				continue
			}
			base := name[strings.LastIndexByte(name, '/')+1:]
			if info != "" {
				files[info] = append(files[info], base)
			}
			for d := pathDir(name); ; d = pathDir(d) {
				f := filepath.Join(root, filepath.FromSlash(d), ".gitattributes")
				files[f] = append(files[f], base)
				if d == "" {
					break
				}
			}
		}
	}
	for f, bases := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if attributesNameDiff(string(data), bases) {
			return true
		}
	}
	return false
}

// attributesNameDiff reports whether a gitattributes file may give one of the
// files the diff or binary attribute, in any form: set, unset, a value, or in
// a macro. Comments do not count, nor does a line whose pattern cannot match:
// its last part has to match the file's own name. A pattern this does not read
// counts as a match.
func attributesNameDiff(data string, bases []string) bool {
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		fields := strings.Fields(line)
		pattern, attrs := fields[0], fields[1:]
		plain := !strings.HasPrefix(line, "[attr]") && !strings.ContainsAny(pattern, "\"\\[") && !strings.HasSuffix(pattern, "/")
		if !plain {
			attrs = fields // a quoted pattern may hold spaces: read every word
		}
		named := slices.ContainsFunc(attrs, func(attr string) bool {
			name, _, _ := strings.Cut(strings.TrimLeft(attr, "-!"), "=")
			return name == "diff" || name == "binary"
		})
		if !named {
			continue
		}
		if !plain {
			return true
		}
		last := strings.ToLower(pattern[strings.LastIndexByte(pattern, '/')+1:]) // core.ignoreCase may be on
		for _, base := range bases {
			if ok, err := path.Match(last, strings.ToLower(base)); ok || err != nil {
				return true
			}
		}
	}
	return false
}

func isRename(c *object.Change) bool {
	return c.From.Name != "" && c.To.Name != "" && c.From.Name != c.To.Name
}

// Compare copied bytes in spans ending at a newline or 64 bytes. A partial
// final span (<64 bytes without a trailing newline) contributes to file size
// and matches only an identical partial final span at EOF.
func similarity(c *object.Change) (int, error) {
	if c.From.TreeEntry.Hash == c.To.TreeEntry.Hash {
		return 100, nil
	}
	a, e := changeSideContent(c.From)
	if e != nil {
		return 0, e
	}
	b, e := changeSideContent(c.To)
	if e != nil {
		return 0, e
	}
	if len(a) == 0 && len(b) == 0 {
		return 100, nil
	}
	counts := func(s string) map[string]int {
		m := map[string]int{}
		if !strings.Contains(s[:min(len(s), 8000)], "\x00") {
			s = strings.ReplaceAll(s, "\r\n", "\n")
		}
		for len(s) > 0 {
			n := min(64, len(s))
			if j := strings.IndexByte(s[:n], '\n'); j >= 0 {
				n = j + 1
			}
			m[s[:n]] += n
			s = s[n:]
		}
		return m
	}
	left, right := counts(a), counts(b)
	var copied int64
	for span, n := range left {
		copied += int64(min(n, right[span]))
	}
	return int(copied * 100 / int64(max(len(a), len(b)))), nil
}

type exactPathRank struct {
	baseEq    int
	dirPrefix int
	suffix    int
	unmatched int
}

func rankExactRenamePath(from, to string) exactPathRank {
	var r exactPathRank
	if path.Base(from) == path.Base(to) {
		r.baseEq = 1
	}
	fa, ta := strings.Split(from, "/"), strings.Split(to, "/")
	i := 0
	for i < len(fa)-1 && i < len(ta)-1 && fa[i] == ta[i] {
		i++
	}
	keep := 1
	if i > 0 {
		keep = 0
	}
	j := 0
	for j < len(fa)-i-keep && j < len(ta)-i-keep && fa[len(fa)-1-j] == ta[len(ta)-1-j] {
		j++
	}
	r.dirPrefix = i
	r.suffix = j
	r.unmatched = (len(fa) - i - j) + (len(ta) - i - j)
	return r
}

func (r exactPathRank) strictlyDominates(o exactPathRank) bool {
	if r.baseEq != o.baseEq {
		return r.baseEq > o.baseEq
	}
	ge := r.dirPrefix >= o.dirPrefix && r.suffix >= o.suffix && r.unmatched <= o.unmatched
	gt := r.dirPrefix > o.dirPrefix || r.suffix > o.suffix || r.unmatched < o.unmatched
	return ge && gt
}

func pairExactRenames(added, deleted object.Changes, kept *object.Changes) error {
	type exactKey struct {
		typeClass int
		hash      plumbing.Hash
	}
	type bucket struct {
		adds []int
		dels []int
	}
	var keys []exactKey
	buckets := map[exactKey]*bucket{}
	getBucket := func(k exactKey) *bucket {
		b, ok := buckets[k]
		if !ok {
			b = &bucket{}
			buckets[k] = b
			keys = append(keys, k)
		}
		return b
	}
	for i, c := range added {
		if c != nil {
			b := getBucket(exactKey{entryTypeClass(c.To.TreeEntry.Mode), c.To.TreeEntry.Hash})
			b.adds = append(b.adds, i)
		}
	}
	for i, c := range deleted {
		if c != nil {
			k := exactKey{entryTypeClass(c.From.TreeEntry.Mode), c.From.TreeEntry.Hash}
			if b, ok := buckets[k]; ok {
				b.dels = append(b.dels, i)
			}
		}
	}
	for _, k := range keys {
		b := buckets[k]
		if len(b.adds) == 0 || len(b.dels) == 0 {
			continue
		}
		if len(b.adds) == 1 && len(b.dels) == 1 {
			aIdx, dIdx := b.adds[0], b.dels[0]
			*kept = append(*kept, &object.Change{From: deleted[dIdx].From, To: added[aIdx].To})
			added[aIdx], deleted[dIdx] = nil, nil
			continue
		}
		// Pass 1: unique matching basename within this identical-blob bucket.
		addByBase := map[string][]int{}
		delByBase := map[string][]int{}
		for _, aIdx := range b.adds {
			base := path.Base(added[aIdx].To.Name)
			addByBase[base] = append(addByBase[base], aIdx)
		}
		for _, dIdx := range b.dels {
			base := path.Base(deleted[dIdx].From.Name)
			delByBase[base] = append(delByBase[base], dIdx)
		}
		for _, aIdx := range b.adds {
			base := path.Base(added[aIdx].To.Name)
			if len(addByBase[base]) == 1 && len(delByBase[base]) == 1 {
				dIdx := delByBase[base][0]
				*kept = append(*kept, &object.Change{From: deleted[dIdx].From, To: added[aIdx].To})
				added[aIdx], deleted[dIdx] = nil, nil
			}
		}
		// Collect remaining unmatched entries in this bucket.
		remAdds := b.adds[:0]
		for _, aIdx := range b.adds {
			if added[aIdx] != nil {
				remAdds = append(remAdds, aIdx)
			}
		}
		remDels := b.dels[:0]
		for _, dIdx := range b.dels {
			if deleted[dIdx] != nil {
				remDels = append(remDels, dIdx)
			}
		}
		if len(remAdds) == 0 || len(remDels) == 0 {
			continue
		}
		if len(remDels) > 4096/len(remAdds) {
			return ErrUnsupported
		}
		type exactPair struct {
			a, d int
			rank exactPathRank
		}
		cands := make([]exactPair, 0, len(remAdds)*len(remDels))
		for _, aIdx := range remAdds {
			for _, dIdx := range remDels {
				cands = append(cands, exactPair{
					a:    aIdx,
					d:    dIdx,
					rank: rankExactRenamePath(deleted[dIdx].From.Name, added[aIdx].To.Name),
				})
			}
		}
		sort.SliceStable(cands, func(i, j int) bool {
			ri, rj := cands[i].rank, cands[j].rank
			if ri.baseEq != rj.baseEq {
				return ri.baseEq > rj.baseEq
			}
			if ri.dirPrefix+ri.suffix != rj.dirPrefix+rj.suffix {
				return ri.dirPrefix+ri.suffix > rj.dirPrefix+rj.suffix
			}
			if ri.unmatched != rj.unmatched {
				return ri.unmatched < rj.unmatched
			}
			return ri.suffix > rj.suffix
		})
		for i, p := range cands {
			if added[p.a] == nil || deleted[p.d] == nil {
				continue
			}
			for _, q := range cands[i+1:] {
				if (p.a == q.a || p.d == q.d) && added[q.a] != nil && deleted[q.d] != nil {
					if !p.rank.strictlyDominates(q.rank) {
						return ErrUnsupported
					}
				}
			}
			*kept = append(*kept, &object.Change{From: deleted[p.d].From, To: added[p.a].To})
			added[p.a], deleted[p.d] = nil, nil
		}
	}
	return nil
}

func comparisonChanges(base, target *object.Tree, noRenames bool, paths []string) (object.Changes, error) {
	changes, err := object.DiffTree(base, target)
	if err != nil {
		return nil, err
	}
	var added, deleted object.Changes
	kept := changes[:0]
	for _, c := range changes {
		name := c.To.Name
		if name == "" {
			name = c.From.Name
		}
		if len(paths) > 0 && !statusMatches(paths, name) {
			continue
		}
		// A confined read does not load oversized content to score a rename.
		if _, _, withheld, _ := confinedWithheld(c); withheld {
			kept = append(kept, c)
		} else if !noRenames && c.From.Name == "" {
			added = append(added, c)
		} else if !noRenames && c.To.Name == "" {
			deleted = append(deleted, c)
		} else {
			kept = append(kept, c)
		}
	}
	if !noRenames {
		if err := pairExactRenames(added, deleted, &kept); err != nil {
			return nil, err
		}
		compact := func(list object.Changes) object.Changes {
			out := list[:0]
			for _, c := range list {
				if c != nil {
					out = append(out, c)
				}
			}
			return out
		}
		added = compact(added)
		deleted = compact(deleted)
	}
	if len(added) > 0 && len(deleted) > 4096/len(added) {
		return nil, ErrUnsupported
	}
	type pair struct {
		a, d  int
		score int
	}
	var pairs []pair
	for a, to := range added {
		for d, from := range deleted {
			if entryTypeClass(from.From.TreeEntry.Mode) != entryTypeClass(to.To.TreeEntry.Mode) {
				continue
			}
			c := &object.Change{From: from.From, To: to.To}
			if c.From.TreeEntry.Hash != c.To.TreeEntry.Hash && (c.From.TreeEntry.Mode == filemode.Submodule || c.From.TreeEntry.Mode == filemode.Symlink) {
				continue
			}
			score, e := similarity(c)
			if e != nil {
				return nil, e
			}
			if score >= 50 {
				pairs = append(pairs, pair{a, d, score})
			}
		}
	}
	sort.SliceStable(pairs, func(i, j int) bool { return pairs[i].score > pairs[j].score })
	for i, p := range pairs {
		if added[p.a] == nil || deleted[p.d] == nil {
			continue
		}
		for _, q := range pairs[i+1:] {
			if p.score != q.score {
				break
			}
			if (p.a == q.a || p.d == q.d) && added[q.a] != nil && deleted[q.d] != nil {
				return nil, ErrUnsupported
			}
		}
		kept = append(kept, &object.Change{From: deleted[p.d].From, To: added[p.a].To})
		added[p.a], deleted[p.d] = nil, nil
	}
	for _, rest := range []object.Changes{added, deleted} {
		for _, c := range rest {
			if c != nil {
				kept = append(kept, c)
			}
		}
	}
	key := func(c *object.Change) string {
		if c.To.Name != "" {
			return c.To.Name
		}
		return c.From.Name
	}
	sort.SliceStable(kept, func(i, j int) bool { return key(kept[i]) < key(kept[j]) })
	return kept, nil
}
