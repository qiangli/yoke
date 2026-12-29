package git

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/plumbing/object"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitattributes"
	"github.com/go-git/go-git/v5/plumbing/format/index"
)

// eolFilter converts line ends between the working tree and the repository as
// gitattributes(5) describes for text, eol and the older crlf attribute, and
// as core.autocrlf asks for a path without any of them. go-git does none of
// this: it wrote LF where a rule says eol=crlf, and saw a CRLF file as
// changed.
//
// On checkout, a path without an explicit line ending uses core.autocrlf.
type eolFilter struct {
	drivers      map[string]bool
	repo         *gogit.Repository
	root         string
	autocrlf     bool
	checkoutCRLF bool
	treeAttrs    map[string][]byte // non-nil for archive, keyed by directory
	dirs         map[string][]attrRule
	global, info []attrRule
	macros       map[string][]gitattributes.Attribute
}

// eolAction is what happens to one path.
type eolAction struct {
	clean bool // CRLF becomes LF on the way into the repository
	auto  bool // only when the content looks like text
	crlf  bool // LF becomes CRLF on the way into the working tree
}

type attrRule struct {
	match *regexp.Regexp // on the path relative to the file's directory
	attrs []gitattributes.Attribute
}

func newEOLFilter(repo *gogit.Repository, root string) *eolFilter {
	return worktreeEOLFilter(repo, root, root)
}

func worktreeEOLFilter(repo *gogit.Repository, root, repoRoot string) *eolFilter {
	return buildEOLFilter(repo, root, repoRoot, nil, nil)
}

func buildEOLFilter(repo *gogit.Repository, root, repoRoot string, treeAttrs map[string][]byte, overrides map[string]string) *eolFilter {
	mode := coreAutoCRLF(repo)
	if v, ok := overrides["core.autocrlf"]; ok {
		mode = autocrlfValue(v)
	}
	eol, _ := configValue(repo, "core", "eol")
	if v, ok := overrides["core.eol"]; ok {
		eol = v
	}
	checkoutCRLF := mode == "true" || mode == "false" && (eol == "crlf" || (eol == "" || eol == "native") && runtime.GOOS == "windows")
	f := &eolFilter{
		repo: repo, root: root, treeAttrs: treeAttrs,
		autocrlf:     mode == "true" || mode == "input",
		checkoutCRLF: checkoutCRLF,
		dirs:         map[string][]attrRule{},
		macros:       map[string][]gitattributes.Attribute{},
	}
	if cfgs, err := configSources(repoRoot, ""); err == nil {
		f.drivers = map[string]bool{}
		for _, cfg := range cfgs {
			for _, sub := range cfg.Raw.Section("filter").Subsections {
				if len(sub.Options) > 0 {
					f.drivers[sub.Name] = true
				}
			}
		}
	}
	binary, _ := gitattributes.ParseAttributesLine("[attr]binary -diff -merge -text", nil, true)
	f.macros["binary"] = binary.Attributes
	home, _ := os.UserHomeDir()
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if xdg == "" {
		xdg = filepath.Join(home, ".config")
	}
	attrPath := filepath.Join(xdg, "git", "attributes")
	if v, ok, err := ConfigGet(repoRoot, "core.attributesfile"); err == nil && ok {
		attrPath = v
		if strings.HasPrefix(v, "~/") {
			attrPath = filepath.Join(home, v[2:])
		} else if !filepath.IsAbs(v) {
			attrPath = filepath.Join(root, v)
		}
	}
	f.global = f.read(attrPath, true)
	f.dir("") // the macros of the top file serve every other one
	if gitDir, err := resolveGitDir(repoRoot); err == nil {
		if data, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
			if common := strings.TrimSpace(string(data)); filepath.IsAbs(common) {
				gitDir = common
			} else {
				gitDir = filepath.Join(gitDir, common)
			}
		}
		f.info = f.read(filepath.Join(gitDir, "info", "attributes"), true)
	}
	return f
}

// mayConvert reports whether any path at all can be converted.
func (f *eolFilter) mayConvert() bool {
	if f.autocrlf || len(f.info) > 0 || len(f.dirs[""]) > 0 {
		return true
	}
	idx, err := f.repo.Storer.Index()
	if err != nil {
		return true
	}
	for _, e := range idx.Entries {
		if path.Base(e.Name) == ".gitattributes" {
			return true
		}
	}
	return false
}

// dir returns the rules of the .gitattributes file in directory d.
func (f *eolFilter) dir(d string) []attrRule {
	rules, ok := f.dirs[d]
	if !ok {
		if f.treeAttrs != nil {
			rules = f.parse(f.treeAttrs[d], d == "")
		} else {
			rules = f.read(filepath.Join(f.root, filepath.FromSlash(d), ".gitattributes"), d == "")
		}
		f.dirs[d] = rules
	}
	return rules
}

// read parses an attributes file. A line git would warn about is skipped.
func (f *eolFilter) read(file string, macros bool) []attrRule {
	if fi, err := os.Lstat(file); err != nil || !fi.Mode().IsRegular() {
		return nil // git does not follow a link here either
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	return f.parse(data, macros)
}

func (f *eolFilter) parse(data []byte, macros bool) []attrRule {
	var rules []attrRule
	sc := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	for sc.Scan() {
		line, err := gitattributes.ParseAttributesLine(sc.Text(), nil, macros)
		if err != nil || line.Name == "" {
			continue
		}
		if line.Pattern == nil {
			f.macros[line.Name] = line.Attributes
			continue
		}
		if match := attrPattern(line.Name); match != nil {
			rules = append(rules, attrRule{match, line.Attributes})
		}
	}
	return rules
}

// attrPattern compiles a pattern of an attributes file. As in git, one
// without a slash matches the last part of a path at any depth, one with a
// slash matches from the file's directory, and one that ends in a slash or
// starts with "!" matches nothing.
func attrPattern(p string) *regexp.Regexp {
	if strings.HasSuffix(p, "/") || strings.HasPrefix(p, "!") {
		return nil
	}
	var b strings.Builder
	b.WriteString("^")
	if !strings.Contains(p, "/") {
		b.WriteString("(?:.*/)?")
	}
	p = strings.TrimPrefix(p, "/")
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case strings.HasPrefix(p[i:], "**/") && (i == 0 || p[i-1] == '/'):
			b.WriteString("(?:.*/)?")
			i += 2
		case p[i:] == "**" && i > 0 && p[i-1] == '/':
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '\\' && i+1 < len(p):
			i++
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		case c == '[' && strings.IndexByte(p[i+1:], ']') > 0:
			class := p[i+1 : i+1+strings.IndexByte(p[i+1:], ']')]
			i += len(class) + 1
			not := ""
			if class[0] == '!' || class[0] == '^' {
				not, class = "^", class[1:]
			}
			b.WriteString("[" + not + strings.NewReplacer(`\`, `\\`, "[", `\[`).Replace(class) + "]")
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	re, err := regexp.Compile("(?s)" + b.String() + "$")
	if err != nil {
		return nil
	}
	return re
}

// visitAttrs applies path attributes in order from the root to info/attributes.
func (f *eolFilter) visitAttrs(name string, visit func(gitattributes.Attribute)) {
	var set func(attrs []gitattributes.Attribute, depth int)
	set = func(attrs []gitattributes.Attribute, depth int) {
		for _, a := range attrs {
			visit(a)
			if a.IsSet() && depth < 10 {
				set(f.macros[a.Name()], depth+1)
			}
		}
	}
	apply := func(rules []attrRule, rel string) {
		for _, r := range rules {
			if r.match.MatchString(rel) {
				set(r.attrs, 0)
			}
		}
	}
	apply(f.global, name)
	apply(f.dir(""), name)
	for i := range len(name) {
		if name[i] == '/' {
			apply(f.dir(name[:i]), name[i+1:])
		}
	}
	apply(f.info, name)
}

func (f *eolFilter) action(name string) eolAction {
	var text, eol, crlf gitattributes.Attribute
	f.visitAttrs(name, func(a gitattributes.Attribute) {
		switch a.Name() {
		case "text":
			text = a
		case "eol":
			eol = a
		case "crlf":
			crlf = a
		}
	})

	// convert.c: text decides, and crlf where text says nothing.
	checkoutCRLF := f.checkoutCRLF
	switch valueOf(eol) {
	case "crlf":
		checkoutCRLF = true
	case "lf":
		checkoutCRLF = false
	}
	for _, a := range []gitattributes.Attribute{text, crlf} {
		switch {
		case a == nil || a.IsUnspecified():
			continue
		case a.IsUnset():
			return eolAction{}
		case a.Value() == "input":
			return eolAction{clean: true}
		case a.IsSet():
			return eolAction{clean: true, crlf: checkoutCRLF}
		case a.Value() == "auto":
			return eolAction{clean: true, auto: true, crlf: checkoutCRLF}
		}
	}
	switch valueOf(eol) {
	case "crlf":
		return eolAction{clean: true, crlf: true}
	case "lf":
		return eolAction{clean: true}
	}
	return eolAction{clean: f.autocrlf, auto: true, crlf: f.autocrlf && f.checkoutCRLF}
}

func valueOf(a gitattributes.Attribute) string {
	if a == nil {
		return ""
	}
	return a.Value()
}

// refuseConversion checks the final attribute value after directory rules,
// macros and info/attributes have been resolved.
func (f *eolFilter) refuseConversion(name string) error {
	var active [3]bool
	attrs := [...]string{"filter", "ident", "working-tree-encoding"}
	f.visitAttrs(name, func(a gitattributes.Attribute) {
		for i, key := range attrs {
			if a.Name() == key {
				active[i] = !a.IsUnset() && !a.IsUnspecified() && (key != "filter" || f.drivers == nil || f.drivers[a.Value()])
			}
		}
	})
	for i, on := range active {
		if on {
			return fmt.Errorf("native git cannot convert %q with attribute %s", name, attrs[i])
		}
	}
	return nil
}

// Check each incoming directory's attributes before the first checkout write.
func (f *eolFilter) checkoutAttributes(tree *object.Tree, names []string) error {
	for _, name := range names {
		if err := f.refuseConversion(name); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for _, name := range names {
		for dir := path.Dir(name); ; dir = path.Dir(dir) {
			if seen[dir] {
				break
			}
			seen[dir] = true
			key := dir
			if key == "." {
				key = ""
			}
			file, err := tree.File(path.Join(dir, ".gitattributes"))
			if err == nil && file.Mode.IsFile() && file.Mode != filemode.Symlink {
				data, err := file.Contents()
				if err != nil {
					return err
				}
				f.dirs[key] = f.parse([]byte(data), key == "")
			} else if err != nil && !errors.Is(err, object.ErrFileNotFound) {
				return err
			}
			if dir == "." {
				break
			}
		}
	}
	for _, name := range names {
		if err := f.refuseConversion(name); err != nil {
			return err
		}
	}
	return nil
}

// toGit returns the content of a working-tree file as git stores it. inIndex
// is the path's current blob, or zero: a file that is only presumed to be
// text and was stored with CR is left alone.
func (f *eolFilter) toGit(name string, content []byte, inIndex plumbing.Hash) []byte {
	if !bytes.Contains(content, []byte("\r\n")) {
		return content
	}
	act := f.action(name)
	if !act.clean || act.auto && (gatherCRLFStats(content).binary() || blobHasCR(f.repo, inIndex)) {
		return content
	}
	return bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
}

// toWorktree returns stored content as git writes it to the working tree.
func (f *eolFilter) toWorktree(name string, content []byte) []byte {
	act := f.action(name)
	if !act.crlf {
		return content
	}
	stats := gatherCRLFStats(content)
	if act.auto && (stats.binary() || stats.crlf > 0) {
		return content
	}
	if bytes.Count(content, []byte("\n")) == stats.crlf {
		return content // no LF without a CR
	}
	content = bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(content, []byte("\n"), []byte("\r\n"))
}

// convertCheckout gives the files a checkout just wrote the line ends their
// attributes ask for. names limits it; nil means every file in the index. A
// file that does not hold exactly what the index records is somebody's work
// and is left alone.
//
// It runs after the whole checkout, when every .gitattributes file is there.
func convertCheckout(repo *gogit.Repository, root string, names []string) error {
	filter := newEOLFilter(repo, root)
	idx, err := repo.Storer.Index()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	changed, err := filter.convertEntries(idx, names)
	if err != nil {
		return err
	}
	if !changed {
		return nil
	}
	if err := repo.Storer.SetIndex(idx); err != nil {
		return fmt.Errorf("write index: %w", err)
	}
	return nil
}

func (f *eolFilter) convertEntries(idx *index.Index, names []string) (changed bool, err error) {
	var only map[string]bool
	if names != nil {
		only = make(map[string]bool, len(names))
		for _, n := range names {
			only[n] = true
		}
	}
	for _, e := range idx.Entries {
		if e.Mode != filemode.Regular && e.Mode != filemode.Executable || e.Stage != 0 && e.Stage != index.Merged {
			continue
		}
		if only != nil && !only[e.Name] || !f.action(e.Name).crlf || symlinkedParent(f.root, e.Name) != "" {
			continue
		}
		full := filepath.Join(f.root, filepath.FromSlash(e.Name))
		fi, err := os.Lstat(full)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		content, err := os.ReadFile(full)
		if err != nil {
			return changed, err
		}
		conv := f.toWorktree(e.Name, content)
		if len(conv) == len(content) || plumbing.ComputeHash(plumbing.BlobObject, content) != e.Hash {
			continue
		}
		if err := writeFile(f.root, e.Name, conv); err != nil {
			return changed, fmt.Errorf("write %s: %w", e.Name, err)
		}
		if fi, err = os.Lstat(full); err != nil {
			return changed, err
		}
		e.Size, e.ModifiedAt = uint32(fi.Size()), fi.ModTime()
		if e.CreatedAt.IsZero() {
			e.CreatedAt = time.Now()
		}
		changed = true
	}
	return changed, nil
}
