package git

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"
)

type ignoreRule struct {
	source, text string
	line         int
	domain       int
	parts        []string
	directory    bool
	negative     bool
	anchored     bool
}

func readIgnoreRules(root, source string, domain []string) ([]ignoreRule, error) {
	file := source
	if !filepath.IsAbs(file) {
		file = filepath.Join(root, source)
	}
	info, err := os.Lstat(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		if info.Mode()&os.ModeSymlink != 0 && filepath.Base(file) == ".gitignore" {
			return nil, nil
		}
		// Explicit excludes may point to /dev/null.
		if file == os.DevNull {
			return nil, nil
		}
		return nil, ErrUnsupported
	}
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rules []ignoreRule
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if n == 1 {
			line = strings.TrimPrefix(line, "\xef\xbb\xbf")
		}
		if strings.HasPrefix(line, "#") || strings.TrimSpace(line) == "" {
			continue
		}
		pattern, neg := strings.CutPrefix(line, "!")
		for strings.HasSuffix(pattern, " ") {
			prefix := pattern[:len(pattern)-1]
			slashes := len(prefix) - len(strings.TrimRight(prefix, "\\"))
			if slashes%2 != 0 {
				break
			}
			pattern = prefix
		}
		pattern, directory := strings.CutSuffix(pattern, "/")
		anchored := strings.Contains(pattern, "/")
		pattern = strings.TrimPrefix(pattern, "/")
		if pattern == "" {
			continue
		}
		if strings.Contains(pattern, "[:") {
			return nil, ErrUnsupported
		}
		rules = append(rules, ignoreRule{source: source, text: line, line: n, domain: len(domain),
			parts: strings.Split(pattern, "/"), directory: directory, negative: neg, anchored: anchored})
	}
	return rules, sc.Err()
}

type ignoreLookup struct {
	root   string
	base   []ignoreRule
	perDir map[string][]ignoreRule
	fold   bool
}

func newIgnoreLookup(root string) (*ignoreLookup, error) {
	_, common, err := mainGitDir(root)
	if err != nil {
		return nil, err
	}
	cfg, err := configValues(root, "core.excludesfile", "")
	if err != nil {
		return nil, err
	}
	global := ""
	if len(cfg) > 0 {
		global = cfg[len(cfg)-1]
		if strings.HasPrefix(global, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return nil, err
			}
			global = filepath.Join(home, global[2:])
		}
	} else if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		global = filepath.Join(xdg, "git", "ignore")
	} else if home, err := os.UserHomeDir(); err == nil {
		global = filepath.Join(home, ".config", "git", "ignore")
	}
	lookup := &ignoreLookup{root: root, perDir: map[string][]ignoreRule{}}
	if values, err := configValues(root, "core.ignorecase", ""); err != nil {
		return nil, err
	} else if len(values) > 0 {
		switch strings.ToLower(values[len(values)-1]) {
		case "", "true", "yes", "on", "1":
			lookup.fold = true
		}
	}
	info := filepath.Join(common, "info", "exclude")
	if filepath.Clean(common) == filepath.Join(root, ".git") {
		info = ".git/info/exclude"
	}
	for _, file := range []string{global, info} {
		if file == "" {
			continue
		}
		rules, err := readIgnoreRules(root, file, nil)
		if err != nil {
			return nil, err
		}
		lookup.base = append(lookup.base, rules...)
	}
	return lookup, nil
}

func (l *ignoreLookup) match(name string, directory bool) (ignoreRule, gitignore.MatchResult, error) {
	parts := strings.Split(name, "/")
	rules := append([]ignoreRule(nil), l.base...)
	var match ignoreRule
	var result gitignore.MatchResult
	for i := range parts {
		parent := strings.Join(parts[:i], "/")
		local, ok := l.perDir[parent]
		if !ok {
			var err error
			local, err = readIgnoreRules(l.root, filepath.Join(parent, ".gitignore"), parts[:i])
			if err != nil {
				// A missing parent is allowed, but a non-directory parent
				// cannot supply rules for its purported children.
				return match, result, err
			}
			l.perDir[parent] = local
		}
		rules = append(rules, local...)
		result = gitignore.NoMatch
		for j := len(rules) - 1; j >= 0; j-- {
			rule := rules[j]
			if i < rule.domain || rule.directory && i == len(parts)-1 && !directory {
				continue
			}
			path := parts[rule.domain : i+1]
			if !rule.anchored {
				path = path[len(path)-1:]
			}
			if ignoreGlob(rule.parts, path, l.fold) {
				match, result = rule, gitignore.Exclude
				if rule.negative {
					result = gitignore.Include
				}
				break
			}
		}
		if result == gitignore.Exclude {
			break // rules below an excluded directory cannot re-include its contents
		}
	}
	return match, result, nil
}

func ignoreGlob(pattern, path []string, fold bool) bool {
	for len(pattern) > 0 {
		if len(path) == 0 {
			return false
		}
		if pattern[0] == "**" && len(pattern) > 1 {
			for i := range path {
				if ignoreGlob(pattern[1:], path[i:], fold) {
					return true
				}
			}
			return false
		}
		if pattern[0] == "**" && len(pattern) == 1 {
			return true
		}
		p, text := pattern[0], path[0]
		if fold {
			p, text = asciiLower(p), asciiLower(text)
		}
		if !wildmatchFlat(p, text) {
			return false
		}
		pattern, path = pattern[1:], path[1:]
	}
	return len(path) == 0
}

func nativeCheckIgnore(_ context.Context, dir string, args []string) (*ExecResult, error) {
	var verbose, quiet, noIndex, end bool
	var paths []string
	for _, arg := range args {
		switch {
		case end || !strings.HasPrefix(arg, "-"):
			paths = append(paths, arg)
		case arg == "--":
			end = true
		case arg == "-v" || arg == "--verbose":
			verbose = true
		case arg == "-q" || arg == "--quiet":
			quiet = true
		case arg == "--no-index":
			noIndex = true
		default:
			return nil, ErrUnsupported
		}
	}
	if len(paths) == 0 || quiet && (verbose || len(paths) != 1) {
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
	root := wt.Filesystem.Root()
	lookup, err := newIgnoreLookup(root)
	if err != nil {
		return nil, err
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	code := 1
	for _, raw := range paths {
		name, err := writePath(root, dir, raw)
		if err != nil {
			return writePathFailure(err)
		}
		directory := strings.HasSuffix(name, "/")
		name = strings.TrimSuffix(name, "/")
		if name == "" || symlinkedParent(root, name) != "" || strings.HasPrefix(raw, ":") {
			return nil, ErrUnsupported
		}
		tracked := false
		for _, e := range idx.Entries {
			tracked = tracked || e.Name == name || directory && strings.HasPrefix(e.Name, name+"/")
			if e.Mode == filemode.Submodule && strings.HasPrefix(name, e.Name+"/") {
				return nil, ErrUnsupported
			}
		}
		if tracked && !noIndex {
			continue
		}
		if info, err := os.Lstat(filepath.Join(root, name)); err == nil {
			directory = directory || info.IsDir()
		}
		rule, result, err := lookup.match(name, directory)
		if err != nil {
			return nil, err
		}
		if result == gitignore.Exclude {
			code = 0
			if !verbose && !quiet {
				fmt.Fprintln(&out, quotePath(raw, false))
			}
		}
		if verbose && result != gitignore.NoMatch {
			code = 0
			fmt.Fprintf(&out, "%s:%d:%s\t%s\n", quotePath(filepath.ToSlash(rule.source), false), rule.line, rule.text, quotePath(raw, false))
		}
	}
	return &ExecResult{Stdout: out.String(), ExitCode: code}, nil
}

// lsFilesDirectories adds the untracked directories that status omits
// because they contain no visible files.
func lsFilesDirectories(root, prefix string, ps *porcelainState, paths []string) ([]string, error) {
	lookup, err := newIgnoreLookup(root)
	if err != nil {
		return nil, err
	}
	tracked := map[string]bool{}
	for _, e := range ps.idx.Entries {
		tracked[e.Name] = true
		for d := pathDir(e.Name); d != ""; d = pathDir(d) {
			tracked[d] = true
		}
	}
	start := filepath.Join(root, filepath.FromSlash(prefix))
	err = filepath.WalkDir(start, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() || full == start {
			return nil
		}
		if d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		if _, err := ps.idx.Entry(name); err == nil {
			return filepath.SkipDir
		}
		if tracked[name] {
			return nil
		}
		_, result, err := lookup.match(name, true)
		if err != nil {
			return err
		}
		if result != gitignore.Exclude {
			paths = append(paths, name+"/")
		}
		return filepath.SkipDir
	})
	if err != nil {
		return nil, err
	}
	return sortedUnique(paths), nil
}
