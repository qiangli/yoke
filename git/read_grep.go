package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func nativeGrep(_ context.Context, dir string, args []string) (*ExecResult, error) {
	var ignoreCase, filesOnly, lineNumbers, quiet, havePattern bool
	var patterns []string
	var count, invert, word, implicitPattern, noNames bool
	var operands, rawPaths []string
	mode := byte('G')
flags:
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			if !havePattern && i+1 < len(args) {
				patterns, havePattern = append(patterns, args[i+1]), true
				i++
			}
			rawPaths = args[i+1:]
			break flags
		case arg == "-e":
			if i+1 == len(args) || len(operands) != 0 || implicitPattern {
				return nil, ErrUnsupported
			}
			i++
			patterns, havePattern = append(patterns, args[i]), true
		case arg == "--count":
			count = true
		case arg == "--invert-match":
			invert = true
		case arg == "--word-regexp":
			word = true
		case arg == "--quiet":
			quiet = true
		case arg == "--line-number":
			lineNumbers = true
		case arg == "--files-with-matches" || arg == "--name-only":
			filesOnly = true
		case arg == "--ignore-case":
			ignoreCase = true
		case arg == "--extended-regexp":
			mode = 'E'
		case arg == "--fixed-strings":
			mode = 'F'
		case arg == "--basic-regexp":
			mode = 'G'
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			for _, flag := range arg[1:] {
				switch flag {
				case 'c':
					count = true
				case 'v':
					invert = true
				case 'w':
					word = true
				case 'i':
					ignoreCase = true
				case 'l':
					filesOnly = true
				case 'n':
					lineNumbers = true
				case 'q':
					quiet = true
				case 'h':
					noNames = true
				case 'H':
					noNames = false
				case 'E', 'F', 'G':
					mode = byte(flag)
				default:
					return nil, ErrUnsupported
				}
			}
		case arg == "(" || arg == ")":
			// Standalone parentheses group expressions. With -e they are literal BRE patterns.
			return nil, ErrUnsupported
		case !havePattern:
			implicitPattern = true
			patterns, havePattern = append(patterns, arg), true
		default:
			operands = append(operands, arg)
		}
	}
	if !havePattern || count && filesOnly {
		return nil, ErrUnsupported
	}
	var matchers []func(string) bool
	localeSensitive := word || mode != 'F' && ignoreCase
	for _, pattern := range patterns {
		if strings.Contains(pattern, "\n") || word && pattern == "" {
			return nil, ErrUnsupported
		}
		match, err := grepMatcher(pattern, mode, ignoreCase, word)
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, match)
		localeSensitive = localeSensitive || mode != 'F' && strings.Contains(pattern, ".")
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	var revs []string
	var hashes []plumbing.Hash
	for _, arg := range operands {
		if strings.Contains(arg, ":") {
			return nil, ErrUnsupported
		}
		h, err := resolveObjectName(repo, arg)
		if err != nil {
			if slices.Contains(args, "--") {
				return nil, ErrUnsupported
			}
			if _, statErr := os.Lstat(filepath.Join(dir, arg)); statErr != nil && !strings.ContainsAny(arg, "*?[") {
				return &ExecResult{Stderr: fmt.Sprintf("fatal: ambiguous argument '%s': unknown revision or path not in the working tree.\n", arg), ExitCode: 128}, nil
			}
			rawPaths = append(rawPaths, arg)
			continue
		}
		if len(rawPaths) != 0 && !slices.Contains(args, "--") {
			return nil, ErrUnsupported
		}
		revs, hashes = append(revs, arg), append(hashes, h)
	}
	paths, err := readPathspecs(repo, dir, rawPaths, true)
	if err != nil {
		return nil, err
	}
	root, prefix := "", "."
	wt, wtErr := repo.Worktree()
	if wtErr == nil {
		root = wt.Filesystem.Root()
		prefix = relToRepoRoot(root, dir, ".")
	}
	if len(rawPaths) == 0 && prefix != "." {
		paths = []string{filepath.ToSlash(prefix)}
	}
	if cfg, err := repo.Config(); err != nil || len(cfg.Raw.Section("grep").Options) != 0 {
		return nil, ErrUnsupported
	}

	var b strings.Builder
	found := false
	emit := func(rev, name, data string) error {
		if localeSensitive &&
			strings.IndexFunc(data, func(r rune) bool { return r > 127 }) >= 0 {
			return ErrUnsupported // regex byte and case rules depend on the locale
		}
		if prefix != "." {
			rel, err := filepath.Rel(prefix, filepath.FromSlash(name))
			if err != nil {
				return err
			}
			name = filepath.ToSlash(rel)
		}
		quoted := quotePath(name, false)
		if rev != "" {
			quoted = rev + ":" + quoted
		}
		binary := strings.IndexByte(data[:min(len(data), 8000)], 0) >= 0
		if data == "" {
			return nil
		}
		label := quoted + ":"
		if noNames {
			label = ""
		}
		matches := 0
		for n, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
			if slices.ContainsFunc(matchers, func(match func(string) bool) bool { return match(line) }) == invert {
				continue
			}
			found = true
			switch {
			case quiet:
				return errGrepFound
			case filesOnly:
				fmt.Fprintln(&b, quoted)
				return nil
			case count:
				matches++
			case binary:
				fmt.Fprintf(&b, "Binary file %s matches\n", quoted)
				return nil
			case lineNumbers:
				fmt.Fprintf(&b, "%s%d:%s\n", label, n+1, line)
			default:
				fmt.Fprintf(&b, "%s%s\n", label, line)
			}
		}
		if matches > 0 {
			fmt.Fprintf(&b, "%s%d\n", label, matches)
		}
		return nil
	}
	selected := func(name string) bool {
		return len(paths) == 0 || statusMatches(paths, name)
	}
	if len(revs) > 0 {
		for i, h := range hashes {
			tree, err := peelToTree(repo, h, &RevPath{Rev: revs[i]})
			if err != nil {
				return nil, ErrUnsupported
			}
			err = tree.Files().ForEach(func(f *object.File) error {
				if entryTypeClass(f.Mode) != 1 || !selected(f.Name) {
					return nil
				}
				data, err := f.Contents()
				if err != nil {
					return err
				}
				return emit(revs[i], f.Name, data)
			})
			if errors.Is(err, errGrepFound) {
				return &ExecResult{}, nil
			}
			if err != nil {
				return nil, ErrUnsupported
			}
		}
	} else {
		if root == "" {
			return nil, ErrUnsupported
		}
		idx, err := repo.Storer.Index()
		if err != nil {
			return nil, ErrUnsupported
		}
		modes := map[string]filemode.FileMode{}
		for _, e := range idx.Entries {
			if selected(e.Name) {
				modes[e.Name] = e.Mode
			}
		}
		names := make([]string, 0, len(modes))
		for name := range modes {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if entryTypeClass(modes[name]) != 1 {
				continue
			}
			if !filepath.IsLocal(filepath.FromSlash(name)) {
				return nil, ErrUnsupported
			}
			if symlinkedParent(root, name) != "" {
				continue
			}
			info, err := wt.Filesystem.Lstat(name)
			if os.IsNotExist(err) || (err == nil && !info.Mode().IsRegular()) {
				continue
			}
			if err != nil {
				return nil, ErrUnsupported
			}
			file, err := wt.Filesystem.Open(name)
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(file)
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				return nil, errors.Join(err, closeErr)
			}
			err = emit("", name, string(data))
			if errors.Is(err, errGrepFound) {
				return &ExecResult{}, nil
			}
			if err != nil {
				return nil, err
			}
		}
	}
	if !found {
		return &ExecResult{ExitCode: 1}, nil
	}
	return &ExecResult{Stdout: b.String()}, nil
}

var errGrepFound = errors.New("grep found a match")

func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}

func grepMatcher(pattern string, mode byte, ignoreCase, word bool) (func(string) bool, error) {
	var match func(string) bool
	switch mode {
	case 'F':
		if ignoreCase {
			pattern = asciiLower(pattern)
		}
		if word {
			re := regexp.MustCompile(`(?:^|[^[:alnum:]_])(?:` + regexp.QuoteMeta(pattern) + `)(?:$|[^[:alnum:]_])`)
			match = func(line string) bool {
				if ignoreCase {
					line = asciiLower(line)
				}
				return re.MatchString(line)
			}
			break
		}
		match = func(line string) bool {
			if ignoreCase {
				line = asciiLower(line)
			}
			return strings.Contains(line, pattern)
		}
	case 'E', 'G':
		var re *regexp.Regexp
		if mode == 'E' {
			if strings.ContainsAny(pattern, "\\") {
				return nil, ErrUnsupported // GNU escapes and backreferences
			}
			if _, err := regexp.CompilePOSIX(pattern); err != nil {
				return nil, ErrUnsupported
			}
			if ignoreCase {
				pattern = "(?i)" + pattern
			}
			re, _ = regexp.Compile(pattern)
		} else {
			re, _ = compileBRE(pattern, ignoreCase)
		}
		if re == nil {
			return nil, ErrUnsupported
		}
		if word {
			re, _ = regexp.Compile(`(?:^|[^[:alnum:]_])(?:` + re.String() + `)(?:$|[^[:alnum:]_])`)
		}
		match = re.MatchString
	}
	return match, nil
}
