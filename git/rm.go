package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
)

// Pathspec match strengths, as git's dir.c ranks them; a pathspec's
// "seen" value is the strongest match any index entry gave it.
const (
	psMatchNone = iota
	psMatchRecursively
	psMatchFnmatch
	psMatchExactly
)

// rmPathspec is one pathspec as typed (original, for messages) and as
// matched (match: normalized, relative to the repository root, trailing
// slash preserved).
type rmPathspec struct {
	original string
	literal  bool
	match    string
}

// nativeRm implements git-rm(1):
//
//	git rm [-f | --force] [-n | --dry-run] [-r] [--cached] [-q | --quiet]
//	       [--ignore-unmatch] [--pathspec-from-file=<file> [--pathspec-file-nul]]
//	       [--] [<pathspec>...]
//
// It mirrors builtin/rm.c: pathspecs match index entries (a directory
// prefix needs -r; globs match across '/'); without -f the up-to-date
// check refuses files whose index differs from HEAD and/or the worktree;
// each removed path prints "rm '<path>'" unless -q; -n stops before the
// index or worktree is touched. Shapes it does not reproduce exactly —
// pathspec magic, --sparse, stdin pathspecs, submodules, unmerged,
// intent-to-add or skip-worktree entries — decline with ErrUnsupported.
func nativeRm(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var (
		cached, force, dryRun, quiet, recursive, ignoreUnmatch, fileNul bool
		fromFile                                                        string
		haveFromFile                                                    bool
		specArgs                                                        []string
	)
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			specArgs = append(specArgs, args[i+1:]...)
			i = len(args)
		case a == "--cached":
			cached = true
		case a == "--no-cached":
			cached = false
		case a == "--force":
			force = true
		case a == "--no-force":
			force = false
		case a == "--dry-run":
			dryRun = true
		case a == "--no-dry-run":
			dryRun = false
		case a == "--quiet":
			quiet = true
		case a == "--no-quiet":
			quiet = false
		case a == "--ignore-unmatch":
			ignoreUnmatch = true
		case a == "--no-ignore-unmatch":
			ignoreUnmatch = false
		case a == "--pathspec-file-nul":
			fileNul = true
		case a == "--no-pathspec-file-nul":
			fileNul = false
		case a == "--pathspec-from-file":
			if i+1 >= len(args) {
				return nil, ErrUnsupported
			}
			i++
			fromFile, haveFromFile = args[i], true
		case strings.HasPrefix(a, "--pathspec-from-file="):
			fromFile, haveFromFile = strings.TrimPrefix(a, "--pathspec-from-file="), true
		case a == "--no-pathspec-from-file":
			fromFile, haveFromFile = "", false
		case strings.HasPrefix(a, "--"):
			// --sparse, abbreviations, unknown options: host git decides.
			return nil, ErrUnsupported
		case len(a) > 1 && a[0] == '-':
			// Bundled short switches (-rf, -qn, …), as parse-options allows.
			for _, c := range a[1:] {
				switch c {
				case 'r':
					recursive = true
				case 'f':
					force = true
				case 'n':
					dryRun = true
				case 'q':
					quiet = true
				default:
					return nil, ErrUnsupported
				}
			}
		default:
			specArgs = append(specArgs, a)
		}
	}
	for _, env := range []string{"GIT_LITERAL_PATHSPECS", "GIT_GLOB_PATHSPECS", "GIT_NOGLOB_PATHSPECS", "GIT_ICASE_PATHSPECS"} {
		if os.Getenv(env) != "" {
			return nil, ErrUnsupported
		}
	}
	if haveFromFile && fromFile == "-" {
		return nil, ErrUnsupported // stdin is not plumbed through Exec
	}

	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	wt, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	root := wt.Filesystem.Root()
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	if dir == "" {
		dir = "."
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	if r, err := filepath.EvalSymlinks(absDir); err == nil {
		absDir = r
	}
	prefix, err := filepath.Rel(root, absDir)
	if err != nil {
		return nil, ErrUnsupported
	}
	prefix = filepath.ToSlash(prefix)
	switch {
	case prefix == ".":
		prefix = ""
	case prefix == ".." || strings.HasPrefix(prefix, "../") || prefix == ".git" || strings.HasPrefix(prefix, ".git/"):
		return nil, ErrUnsupported
	default:
		prefix += "/"
	}

	fatal := func(format string, a ...any) (*ExecResult, error) {
		return &ExecResult{Stderr: "fatal: " + fmt.Sprintf(format, a...) + "\n", ExitCode: 128}, nil
	}

	// parse_pathspec: every element is checked for emptiness first, then
	// each is prefixed and normalized. With no arguments in a
	// subdirectory, PATHSPEC_PREFER_CWD makes the directory itself the
	// pathspec.
	parse := func(raw []string) ([]rmPathspec, *ExecResult, error) {
		for _, s := range raw {
			if s == "" {
				r, e := fatal("empty string is not a valid pathspec. please use . instead if you meant to match all paths")
				return nil, r, e
			}
		}
		var out []rmPathspec
		for _, s := range raw {
			spec, literal := strings.CutPrefix(s, ":(literal)")
			if literal && spec == "" {
				return nil, nil, ErrUnsupported
			}
			if !literal && (strings.HasPrefix(s, ":") || strings.Contains(s, "[:")) {
				return nil, nil, ErrUnsupported // pathspec magic / bracket classes
			}
			m, ok, err := normalizePathspec(root, prefix, spec)
			if err != nil {
				return nil, nil, err
			}
			if !ok {
				r, e := fatal("%s: '%s' is outside repository at '%s'", s, s, root)
				return nil, r, e
			}
			out = append(out, rmPathspec{original: s, match: m, literal: literal})
		}
		return out, nil, nil
	}
	specs, res, err := parse(specArgs)
	if res != nil || err != nil {
		return res, err
	}
	if len(specArgs) == 0 && prefix != "" {
		specs = []rmPathspec{{original: prefix, match: prefix}}
	}
	if haveFromFile {
		if len(specs) > 0 {
			return fatal("'%s' and pathspec arguments cannot be used together", "--pathspec-from-file")
		}
		p := fromFile
		if !filepath.IsAbs(p) {
			p = filepath.Join(absDir, p)
		}
		// Windows resolves NUL as a device even when it occurs under a
		// directory. Git treats this pathspec file as missing.
		if runtime.GOOS == "windows" && strings.EqualFold(filepath.Base(p), "nul") {
			if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeDevice != 0 {
				return fatal("could not open '%s' for reading: No such file or directory", fromFile)
			}
		}
		data, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fatal("could not open '%s' for reading: No such file or directory", fromFile)
			}
			return nil, ErrUnsupported
		}
		elems, bad := splitPathspecFile(data, fileNul)
		if bad != "" {
			return fatal("line is badly quoted: %s", bad)
		}
		if specs, res, err = parse(elems); res != nil || err != nil {
			return res, err
		}
	} else if fileNul {
		return fatal("the option '%s' requires '%s'", "--pathspec-file-nul", "--pathspec-from-file")
	}
	if len(specs) == 0 {
		return fatal("No pathspec was given. Which files should I remove?")
	}

	unlock, err := lockWriteIndex(repo, wt)
	if err != nil {
		return nil, err
	}
	defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()
	idx, err := repo.Storer.Index()
	if err != nil || idx.Version > index.EncodeVersionSupported {
		return nil, ErrUnsupported
	}
	for _, e := range idx.Entries {
		if e.SkipWorktree {
			return nil, ErrUnsupported // sparse checkout changes matching
		}
	}

	seen := make([]int, len(specs))
	var list []*index.Entry
	selected := map[string]bool{}
	for _, e := range idx.Entries {
		matched := false
		for i, s := range specs {
			if how := pathspecItemMatch(s.match, e.Name); how != psMatchNone && !(s.literal && how == psMatchFnmatch) {
				matched = true
				if how > seen[i] {
					seen[i] = how
				}
			}
		}
		if !matched {
			continue
		}
		if parent := nestedParent(root, e.Name); parent != "" && (!cached || e.Mode == filemode.Submodule && parent != e.Name) {
			return fatal("path %q belongs to a nested repository", e.Name)
		}
		if e.IntentToAdd || e.Mode == filemode.Submodule && !cached {
			return nil, ErrUnsupported
		}
		if !selected[e.Name] {
			list = append(list, e)
			selected[e.Name] = true
		}
	}
	seenAny := false
	for i, s := range specs {
		if seen[i] != psMatchNone {
			seenAny = true
		} else if ignoreUnmatch {
			continue
		} else {
			return fatal("pathspec '%s' did not match any files", s.original)
		}
		if !recursive && seen[i] == psMatchRecursively {
			name := s.original
			if name == "" {
				name = "."
			}
			return fatal("not removing '%s' recursively without -r", name)
		}
	}
	if !seenAny {
		return &ExecResult{}, nil
	}

	if !force {
		check := list
		if cached {
			check = nil
			head, err := headEntries(repo)
			if err != nil {
				return nil, err
			}
			for _, e := range list {
				if parent := nestedParent(root, e.Name); parent != "" && parent != e.Name {
					if h := head[e.Name]; h.Hash == e.Hash && h.Mode == e.Mode {
						continue
					}
					if !cachedNestedMatches(repo, root, e) {
						return fatal("indexed content differs from HEAD and working file %q", e.Name)
					}
					continue
				}
				check = append(check, e)
			}
		}
		if len(check) > 0 {
			if res, err := rmCheckLocalMods(ctx, repo, wt, root, check, cached); res != nil || err != nil {
				return res, err
			}
		}
	}
	var out strings.Builder
	if !quiet {
		for _, e := range list {
			fmt.Fprintf(&out, "rm '%s'\n", e.Name)
		}
	}
	if dryRun {
		return &ExecResult{Stdout: out.String()}, nil
	}

	drop := make(map[string]bool, len(list))
	for _, e := range list {
		drop[e.Name] = true
	}
	kept := idx.Entries[:0:0]
	for _, e := range idx.Entries {
		if !drop[e.Name] {
			kept = append(kept, e)
		}
	}

	if !cached {
		cwd := strings.TrimSuffix(prefix, "/")
		removed := false
		for _, e := range list {
			if err := rmRemovePath(root, e.Name, cwd); err != nil {
				if !removed {
					// Nothing touched yet: let host git report the errno.
					return nil, ErrUnsupported
				}
				continue
			}
			removed = true
		}
	}

	idx.Entries = kept
	idx.Cache = nil
	if err := repo.Storer.SetIndex(idx); err != nil {
		return &ExecResult{Stdout: out.String(), Stderr: "fatal: Unable to write new index file\n", ExitCode: 128}, nil
	}
	return &ExecResult{Stdout: out.String()}, nil
}

// rmCheckLocalMods is builtin/rm.c's check_local_mod: without -f a path
// may only go when the index matches HEAD and the worktree (or, with
// --cached, either of them). A path already gone from disk (or replaced
// by a directory) always may.
func rmCheckLocalMods(ctx context.Context, repo *gogit.Repository, wt *gogit.Worktree, root string, list []*index.Entry, cached bool) (*ExecResult, error) {
	ps, err := loadPorcelainStateWithConflicts(repo, wt, true)
	if err != nil || (ps.unsupported != "" && ps.unsupported != unsupportedRenames) {
		return nil, ErrUnsupported
	}
	var filesStaged, filesCached, filesLocal []string
	for _, e := range list {
		if e.Stage != 0 {
			continue
		}
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(e.Name)))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				continue
			}
			return nil, ErrUnsupported
		}
		if fi.IsDir() {
			continue
		}
		xy := ps.tracked[e.Name]
		local := xy[1] == 'M' || xy[1] == 'T'
		staged := xy[0] != 0 && xy[0] != ' '
		switch {
		case local && staged:
			filesStaged = append(filesStaged, e.Name)
		case !cached:
			if staged {
				filesCached = append(filesCached, e.Name)
			}
			if local {
				filesLocal = append(filesLocal, e.Name)
			}
		}
	}
	if len(filesStaged)+len(filesCached)+len(filesLocal) == 0 {
		return nil, nil
	}
	hints := true
	if v, found, _ := ConfigGetWithContext(ctx, root, "advice.rmHints"); found {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "false", "no", "off", "0":
			hints = false
		}
	}
	var b strings.Builder
	emit := func(files []string, one, many, hint string) {
		if len(files) == 0 {
			return
		}
		msg := many
		if len(files) == 1 {
			msg = one
		}
		b.WriteString("error: " + msg)
		for _, f := range files {
			b.WriteString("\n    " + f)
		}
		if hints {
			b.WriteString(hint)
		}
		b.WriteString("\n")
	}
	emit(filesStaged,
		"the following file has staged content different from both the\nfile and the HEAD:",
		"the following files have staged content different from both the\nfile and the HEAD:",
		"\n(use -f to force removal)")
	emit(filesCached,
		"the following file has changes staged in the index:",
		"the following files have changes staged in the index:",
		"\n(use --cached to keep the file, or -f to force removal)")
	emit(filesLocal,
		"the following file has local modifications:",
		"the following files have local modifications:",
		"\n(use --cached to keep the file, or -f to force removal)")
	return &ExecResult{Stderr: b.String(), ExitCode: 1}, nil
}

// rmRemovePath is git's remove_path: unlink the file (already missing
// is fine), then prune now-empty parent directories, stopping at the
// directory the command was started from.
func rmRemovePath(root, name, cwd string) error {
	if symlinkedParent(root, name) != "" {
		return nil // what is there is not the tracked file
	}
	full := filepath.Join(root, filepath.FromSlash(name))
	if fi, err := os.Lstat(full); err == nil && fi.IsDir() {
		return fmt.Errorf("%s: is a directory", name)
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for d := path.Dir(name); d != "." && d != "/"; d = path.Dir(d) {
		if d == cwd {
			break
		}
		if os.Remove(filepath.Join(root, filepath.FromSlash(d))) != nil {
			break
		}
	}
	return nil
}

// normalizePathspec joins a cwd-relative pathspec onto the repository
// prefix and folds "//", "." and ".." the way normalize_path_copy does,
// keeping a trailing slash. ok=false means the result escapes the
// repository.
func normalizePathspec(root, prefix, spec string) (string, bool, error) {
	joined := prefix + spec
	if filepath.IsAbs(spec) {
		clean := filepath.Clean(spec)
		rel, err := filepath.Rel(root, clean)
		if err != nil {
			return "", false, ErrUnsupported
		}
		rel = filepath.ToSlash(rel)
		if rel == ".." || strings.HasPrefix(rel, "../") {
			// A logical spelling (/var vs /private/var): resolve the
			// parent only, so a tracked symlink is not followed.
			if d, err := filepath.EvalSymlinks(filepath.Dir(clean)); err == nil {
				if r, err := filepath.Rel(root, filepath.Join(d, filepath.Base(clean))); err == nil {
					rel = filepath.ToSlash(r)
				}
			}
		}
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return "", false, ErrUnsupported // maybe a symlinked spelling of root
		}
		if rel == "." {
			rel = ""
		}
		joined = rel
		if strings.HasSuffix(spec, "/") && rel != "" {
			joined += "/"
		}
	}
	var parts []string
	trailing := strings.HasSuffix(joined, "/")
	for _, seg := range strings.Split(joined, "/") {
		switch seg {
		case "":
		case ".":
			trailing = true
		case "..":
			if len(parts) == 0 {
				return "", false, nil
			}
			parts = parts[:len(parts)-1]
			trailing = true
		default:
			parts = append(parts, seg)
			trailing = false
		}
	}
	if strings.HasSuffix(joined, "/") {
		trailing = true
	}
	m := strings.Join(parts, "/")
	if m != "" && trailing {
		m += "/"
	}
	return m, true, nil
}

// splitPathspecFile splits --pathspec-from-file content: LF (or CRLF)
// lines, or NUL-terminated elements; a line opening with '"' is C-quoted.
// bad is the first badly quoted line, if any.
func splitPathspecFile(data []byte, nul bool) (elems []string, bad string) {
	if len(data) == 0 {
		return nil, ""
	}
	s := string(data)
	if nul {
		return strings.Split(strings.TrimSuffix(s, "\x00"), "\x00"), ""
	}
	s = strings.TrimSuffix(s, "\n")
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "\"") {
			u, ok := unquoteCStyle(line)
			if !ok {
				return nil, line
			}
			line = u
		}
		elems = append(elems, line)
	}
	return elems, ""
}

// unquoteCStyle decodes git's C-style quoting ("a\tb", "\303\251"); text
// after the closing quote is ignored, as unquote_c_style does without
// an end pointer.
func unquoteCStyle(q string) (string, bool) {
	if !strings.HasPrefix(q, "\"") {
		return "", false
	}
	var b []byte
	for i := 1; i < len(q); i++ {
		c := q[i]
		switch c {
		case '"':
			return string(b), true
		case '\\':
			i++
			if i >= len(q) {
				return "", false
			}
			switch e := q[i]; e {
			case 'a':
				b = append(b, '\a')
			case 'b':
				b = append(b, '\b')
			case 'f':
				b = append(b, '\f')
			case 'n':
				b = append(b, '\n')
			case 'r':
				b = append(b, '\r')
			case 't':
				b = append(b, '\t')
			case 'v':
				b = append(b, '\v')
			case '\\', '"':
				b = append(b, e)
			case '0', '1', '2', '3':
				if i+2 >= len(q) || q[i+1] < '0' || q[i+1] > '7' || q[i+2] < '0' || q[i+2] > '7' {
					return "", false
				}
				b = append(b, (e-'0')<<6|(q[i+1]-'0')<<3|(q[i+2]-'0'))
				i += 2
			default:
				return "", false
			}
		default:
			b = append(b, c)
		}
	}
	return "", false
}

// pathspecItemMatch is dir.c's match_pathspec_item for a plain (no
// magic, case-sensitive) pathspec against an index path.
func pathspecItemMatch(match, name string) int {
	if match == "" {
		return psMatchRecursively
	}
	if len(match) <= len(name) && name[:len(match)] == match {
		if len(match) == len(name) {
			return psMatchExactly
		}
		if match[len(match)-1] == '/' || name[len(match)] == '/' {
			return psMatchRecursively
		}
	}
	if strings.ContainsAny(match, "*?[\\") && wildmatchFlat(match, name) {
		return psMatchFnmatch
	}
	return psMatchNone
}

// wildmatchFlat is wildmatch() without WM_PATHNAME — git's mode for
// plain pathspecs — so '*', '?' and bracket classes also match '/'.
func wildmatchFlat(p, s string) bool {
	for len(p) > 0 {
		switch c := p[0]; c {
		case '*':
			for len(p) > 0 && p[0] == '*' {
				p = p[1:]
			}
			if p == "" {
				return true
			}
			for i := 0; i <= len(s); i++ {
				if wildmatchFlat(p, s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if s == "" {
				return false
			}
			p, s = p[1:], s[1:]
		case '[':
			if s == "" {
				return false
			}
			rest, ok := wildmatchClass(p, s[0])
			if !ok {
				return false
			}
			p, s = rest, s[1:]
		case '\\':
			if len(p) < 2 || s == "" || s[0] != p[1] {
				return false
			}
			p, s = p[2:], s[1:]
		default:
			if s == "" || s[0] != c {
				return false
			}
			p, s = p[1:], s[1:]
		}
	}
	return s == ""
}

// wildmatchClass matches t against the bracket expression opening p,
// returning the pattern after it. Malformed (unclosed) classes never
// match, as wildmatch aborts on them.
func wildmatchClass(p string, t byte) (string, bool) {
	i := 1
	negated := false
	if i < len(p) && (p[i] == '!' || p[i] == '^') {
		negated = true
		i++
	}
	matched := false
	var prev byte
	havePrev := false
	for first := true; first || i < len(p) && p[i] != ']'; first = false {
		if i >= len(p) {
			return "", false
		}
		c := p[i]
		switch {
		case c == '\\':
			i++
			if i >= len(p) {
				return "", false
			}
			c = p[i]
			if t == c {
				matched = true
			}
			prev, havePrev = c, true
		case c == '-' && havePrev && i+1 < len(p) && p[i+1] != ']':
			i++
			hi := p[i]
			if hi == '\\' {
				i++
				if i >= len(p) {
					return "", false
				}
				hi = p[i]
			}
			if t >= prev && t <= hi {
				matched = true
			}
			havePrev = false
		default:
			if t == c {
				matched = true
			}
			prev, havePrev = c, true
		}
		i++
	}
	if i >= len(p) {
		return "", false
	}
	if matched == negated {
		return "", false
	}
	return p[i+1:], true
}

func cachedNestedMatches(repo *gogit.Repository, root string, e *index.Entry) bool {
	if symlinkedParent(root, e.Name) != "" {
		return false
	}
	name := filepath.Join(root, e.Name)
	info, err := os.Lstat(name)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	mode, err := filemode.NewFromOSFileMode(info.Mode())
	if err != nil || mode != e.Mode && !(info.Mode().IsRegular() && !coreFileMode(repo) && (e.Mode == filemode.Regular || e.Mode == filemode.Executable)) {
		return false
	}
	var data []byte
	if mode == filemode.Symlink {
		var target string
		target, err = os.Readlink(name)
		data = []byte(target)
	} else if info.Mode().IsRegular() {
		data, err = os.ReadFile(name)
		filter := newEOLFilter(repo, root)
		if filter.refuseConversion(e.Name) != nil {
			return false
		}
		data = filter.toGit(e.Name, data, e.Hash)
	} else {
		return false
	}
	return err == nil && plumbing.ComputeHash(plumbing.BlobObject, data) == e.Hash
}
