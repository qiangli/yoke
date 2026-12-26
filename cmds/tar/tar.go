// Package tarcmd implements tar(1) — the GNU tar common surface:
// -c create, -r append, -x extract, -t list, -f FILE ('-' = stdin/stdout,
// also the default for -c, -t and -x),
// -z gzip, -J xz, -v verbose, -C DIR, --exclude=PATTERN (create), and
// --strip-components=N (extract), -O/--to-stdout (extract), and
// -T/--files-from FILE (names one per line, '-' = stdin).
//
// Portions adapted from https://github.com/u-root/u-root
// pkg/tarutil/tar.go and cmds/core/tar/tar.go (BSD-3-Clause).
// Changes: rewired to tool framework; GNU flag surface incl. old-style
// first-word options ("tar xzf a.tgz"); GNU -t/-tv listing; mode+mtime
// preservation; symlink/hardlink entries; path-traversal refusal on
// extract; --strip-components; member-operand selection; gzip and xz
// auto-detection on read.
package tarcmd

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/tool"

	"github.com/qiangli/yoke/pkg/flagwish"
	"github.com/qiangli/yoke/pkg/lens/tartv"
	"github.com/ulikunitz/xz"
	"golang.org/x/term"
)

var cmd = &tool.Tool{
	Name:     "tar",
	Synopsis: "Create, append to, list, or extract tar archives (append requires uncompressed tar).",
	Usage: "tar -c [-zJv] [-f ARCHIVE] [-C DIR] [--exclude=PATTERN] [-T FILE] FILE...\n" +
		"   or: tar -r [-v] -f ARCHIVE [-C DIR] [-T FILE] FILE...\n" +
		"   or: tar -t [-zJv] [--json] [-f ARCHIVE] [-T FILE] [MEMBER...]\n" +
		"   or: tar -x [-zJv] [-f ARCHIVE] [-C DIR] [--strip-components=N] [-T FILE] [MEMBER...]",
}

// Run is wired in init: a literal would create an initialization
// cycle (run's flag-error paths reference cmd).
func init() { cmd.Run = run; tool.Register(cmd) }

func run(rc *tool.RunContext, args []string) int {
	args = expandOldStyle(args)
	if code := validateTarLongOptions(rc, args); code >= 0 {
		return code
	}
	orderedOperands := orderedCreateOperands(args)

	fs := tool.NewFlags(cmd.Name)
	create := fs.BoolP("create", "c", false, "create a new archive")
	appendMode := fs.BoolP("append", "r", false, "append files to the end of an uncompressed archive")
	extract := fs.BoolP("extract", "x", false, "extract files from an archive")
	list := fs.BoolP("list", "t", false, "list the contents of an archive")
	file := fs.StringP("file", "f", "", "use archive FILE ('-', the default, means stdin/stdout)")
	gz := fs.BoolP("gzip", "z", false, "filter the archive through gzip")
	xzf := fs.BoolP("xz", "J", false, "filter the archive through xz")
	verbose := fs.BoolP("verbose", "v", false, "verbosely list files processed")
	chdir := fs.StringP("directory", "C", "", "change to DIR before performing any operations")
	fs.StringArray("exclude", nil, "exclude files matching PATTERN when creating an archive")
	strip := fs.Uint("strip-components", 0, "strip N leading components from file names on extraction")
	toStdout := fs.BoolP("to-stdout", "O", false, "extract regular-file contents to standard output instead of the filesystem")
	asJSON := fs.Bool("json", false, "format output as JSON")
	filesFrom := fs.StringArrayP("files-from", "T", nil, "get names to create or extract from FILE, one per line ('-' means stdin)")

	operands, code := flagwish.ParseUpstream(rc, cmd, fs, args)
	if code >= 0 {
		return code
	}

	modes := 0
	for _, m := range []bool{*create, *appendMode, *extract, *list} {
		if m {
			modes++
		}
	}
	if modes == 0 {
		return tool.UsageError(rc, cmd, "You must specify one of the '-crtx' options")
	}
	if modes > 1 {
		return tool.UsageError(rc, cmd, "You may not specify more than one '-crtx' option")
	}
	if *file == "" {
		// Like GNU tar as shipped: without -f the archive is standard input
		// or output, but never a terminal.
		switch {
		case *appendMode:
			return tool.UsageError(rc, cmd, "no archive file specified; -r needs -f FILE")
		case *create && isTerminal(rc.Out):
			return tool.UsageError(rc, cmd, "refusing to write archive contents to terminal; use -f FILE, or redirect standard output")
		case !*create && isTerminal(rc.In):
			return tool.UsageError(rc, cmd, "refusing to read archive contents from terminal; use -f FILE, or redirect standard input")
		}
		*file = "-"
	}
	if *asJSON && !*list {
		return tool.UsageError(rc, cmd, "--json is only supported with -t")
	}
	if fs.Changed("strip-components") && !*extract {
		return tool.UsageError(rc, cmd, "--strip-components is only supported with -x")
	}
	if *toStdout && !*extract {
		return tool.UsageError(rc, cmd, "-O/--to-stdout is only supported with -x")
	}
	if *gz && *xzf {
		return tool.UsageError(rc, cmd, "Conflicting compression options: use only one of -z and -J")
	}
	compression := ""
	switch {
	case *gz:
		compression = "gzip"
	case *xzf:
		compression = "xz"
	}
	if *appendMode && compression != "" {
		fmt.Fprintln(rc.Err, "tar:", compressedAppendError)
		return 2
	}
	if *appendMode && *file == "-" {
		return tool.UsageError(rc, cmd, "Cannot update an archive on standard input or output")
	}
	if fs.Changed("exclude") && !*create && !*appendMode {
		return tool.UsageError(rc, cmd, "--exclude is only supported with -c or -r")
	}

	// Base directory for member resolution (-C), resolved against the
	// invocation working directory.
	base := rc.Dir
	if *chdir != "" {
		base = rc.Path(*chdir)
		if fi, err := os.Stat(base); err != nil || !fi.IsDir() {
			fmt.Fprintf(rc.Err, "tar: %s: Cannot chdir: No such file or directory\n", *chdir)
			return 1
		}
	}
	if base == "" {
		base = "."
	}

	if *create || *appendMode {
		// A -T FILE operand stands for the names it lists, in its place,
		// with the exclusions seen before it.
		var expanded []createOperand
		for _, op := range orderedOperands {
			if op.filesFrom == "" {
				expanded = append(expanded, op)
				continue
			}
			names, err := readNameList(rc, op.filesFrom)
			if err != nil {
				fmt.Fprintf(rc.Err, "tar: %v\n", err)
				return 2
			}
			for _, n := range names {
				expanded = append(expanded, createOperand{name: n, excludes: op.excludes})
			}
		}
		if len(expanded) == 0 && *create {
			return tool.UsageError(rc, cmd, "Cowardly refusing to create an empty archive")
		}
		return doCreate(rc, *file, base, expanded, compression, *verbose, *appendMode)
	}
	for _, f := range *filesFrom {
		names, err := readNameList(rc, f)
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			return 2
		}
		operands = append(operands, names...)
	}
	return doRead(rc, *file, base, operands, compression, *verbose, *extract, *toStdout, int(*strip), *asJSON)
}

// isTerminal reports whether stream is a terminal; tests replace it.
var isTerminal = func(stream any) bool {
	f, ok := stream.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// expandOldStyle handles GNU tar's "old option style": a first operand
// of bundled option letters without a leading dash ("tar xzf a.tgz").
// Letters that take an argument (f, C, T) consume subsequent operands in
// order, exactly as GNU documents.
func expandOldStyle(args []string) []string {
	if len(args) == 0 {
		return args
	}
	first := args[0]
	if first == "" || strings.HasPrefix(first, "-") {
		return args
	}
	for _, r := range first {
		if !strings.ContainsRune("crxtzJvfCOT", r) {
			return args // not old-style; leave as an operand
		}
	}
	rest := args[1:]
	var out []string
	for _, r := range first {
		out = append(out, "-"+string(r))
		if (r == 'f' || r == 'C' || r == 'T') && len(rest) > 0 {
			out = append(out, rest[0])
			rest = rest[1:]
		}
	}
	return append(out, rest...)
}

// ---------------------------------------------------------------- create

type createOperand struct {
	name     string
	excludes []string
	// filesFrom, when set, stands for the names listed in that file
	// (-T FILE): they take this operand's place and exclusions.
	filesFrom string
}

// readNameList reads the names of a -T/--files-from FILE, one per line
// ('-' means stdin; a relative path is resolved against the invocation
// directory). Empty lines are skipped. GNU tar also reads option lines
// such as "-C DIR" from the file; that is not supported, and such a line
// is refused rather than archived as a file name.
func readNameList(rc *tool.RunContext, file string) ([]string, error) {
	var r io.Reader
	if file == "-" {
		if rc.In == nil {
			return nil, fmt.Errorf("-T -: no stdin available")
		}
		r = rc.In
	} else {
		f, err := os.Open(rc.Path(file))
		if err != nil {
			return nil, fmt.Errorf("%s: Cannot open: %v", file, err)
		}
		defer f.Close()
		r = f
	}
	var names []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "-") {
			return nil, fmt.Errorf("%s: option line %q in a -T file is not supported; list file names only", file, line)
		}
		names = append(names, line)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%s: %v", file, err)
	}
	return names, nil
}

// tarLongOptions is the canonical long-option grammar used by both the
// ordered scanner and validation. Tar's option order is meaningful for
// --exclude, so accepting pflag's general unique-prefix extension here would
// let an abbreviation bypass the scanner.
var tarLongOptions = map[string]bool{
	"create": true, "append": true, "extract": true, "list": true, "file": true,
	"gzip": true, "xz": true, "verbose": true, "directory": true, "exclude": true,
	"strip-components": true, "to-stdout": true, "json": true, "help": true, "version": true,
	"files-from": true,
}

var tarLongOptionsWithValue = map[string]bool{
	"file": true, "directory": true, "exclude": true, "strip-components": true,
	"files-from": true,
}

func validateTarLongOptions(rc *tool.RunContext, args []string) int {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return -1
		}
		if len(arg) > 1 && arg[0] == '-' && arg[1] != '-' {
			for j, letter := range arg[1:] {
				if strings.ContainsRune("fCT", letter) {
					if j == len(arg)-2 {
						i++ // the value is the next word
					}
					break
				}
				if letter == 'h' && len(args)+len(arg) > 3 {
					return flagwish.NotSupported(rc, cmd, "-h (follow symlinks; copy the files the links point to first, or use --help alone for help)")
				}
				if letter == 'V' && len(args)+len(arg) > 3 {
					return flagwish.NotSupported(rc, cmd, "-V (volume label; leave it out, or use --version alone for the version)")
				}
			}
			continue
		}
		if !strings.HasPrefix(arg, "--") || len(arg) == 2 {
			continue
		}
		name, _, hasValue := strings.Cut(arg[2:], "=")
		if !tarLongOptions[name] {
			return flagwish.NotSupported(rc, cmd, arg)
		}
		if tarLongOptionsWithValue[name] && !hasValue {
			i++
		}
	}
	return -1
}

// orderedCreateOperands preserves the position-sensitive nature of GNU tar
// exclusions. Each file operand is paired with the exclusions that have been
// seen at that point; a later --exclude therefore cannot affect an earlier
// operand. The normal flag parser still owns validation and diagnostics.
func orderedCreateOperands(args []string) []createOperand {
	var operands []createOperand
	var excludes []string
	operand := func(name string) {
		operands = append(operands, createOperand{name: name, excludes: append([]string(nil), excludes...)})
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			for _, name := range args[i+1:] {
				operand(name)
			}
			break
		}
		if strings.HasPrefix(arg, "--") && len(arg) > 2 {
			name, value, equal := strings.Cut(arg[2:], "=")
			if tarLongOptions[name] {
				switch name {
				case "exclude":
					if !equal && i+1 < len(args) {
						i++
						value = args[i]
					}
					excludes = append(excludes, value)
				case "files-from":
					if !equal && i+1 < len(args) {
						i++
						value = args[i]
					}
					operands = append(operands, createOperand{filesFrom: value, excludes: append([]string(nil), excludes...)})
				case "file", "directory", "strip-components":
					if !equal && i+1 < len(args) {
						i++
					}
				}
			}
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" {
			short := arg[1:]
			for pos := 0; pos < len(short); pos++ {
				switch short[pos] {
				case 'f', 'C':
					if pos+1 == len(short) && i+1 < len(args) {
						i++
					}
					pos = len(short)
				case 'T':
					value := short[pos+1:]
					if value == "" && i+1 < len(args) {
						i++
						value = args[i]
					}
					operands = append(operands, createOperand{filesFrom: value, excludes: append([]string(nil), excludes...)})
					pos = len(short)
				}
			}
			continue
		}
		operand(arg)
	}
	return operands
}

var compressedAppendError = errors.New("Cannot update compressed archives. Decompress the archive first.")

// openAppendArchive leaves the file at the first trailer block. Next validates
// headers and seeks over payloads, so even runs of zero blocks inside a member
// are data. A host tar may pad the trailer out to a much larger record.
func openAppendArchive(name string) (*os.File, error) {
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		return nil, err
	}
	end, err := archiveEnd(f)
	if err == nil {
		_, err = f.Seek(end, io.SeekStart)
	}
	if err == nil {
		err = f.Truncate(end)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func archiveEnd(f *os.File) (int64, error) {
	const block = 512
	var end int64
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			// Next also accepts a missing or single-block trailer. Never
			// blindly back up two blocks into the preceding member.
			return end, nil
		}
		if err != nil {
			if end == 0 {
				var magic [6]byte
				_, _ = f.ReadAt(magic[:], 0)
				for _, sig := range []string{"\x1f\x8b", "\xfd7zXZ\x00", "BZh", "\x28\xb5\x2f\xfd", "\x1f\x9d", "LZIP"} {
					if bytes.HasPrefix(magic[:], []byte(sig)) {
						return 0, compressedAppendError
					}
				}
			}
			return 0, err
		}
		// Let Next seek past ordinary payloads. For special headers (including
		// sparse files), logical size need not match physical bytes on disk.
		size := h.Size
		if h.Typeflag != tar.TypeReg || len(h.PAXRecords) != 0 {
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return 0, err
			}
			size = 0
		}
		pos, err := f.Seek(0, io.SeekCurrent)
		if err != nil {
			return 0, err
		}
		end = (pos + size + block - 1) &^ (block - 1)
	}
}

func doCreate(rc *tool.RunContext, archive, base string, operands []createOperand, compression string, verbose, appendMode bool) int {
	var w io.Writer
	var closers []io.Closer
	vout := rc.Out
	if archive == "-" {
		w = rc.Out
		vout = rc.Err // archive occupies stdout; GNU moves -v there
	} else if appendMode {
		f, err := openAppendArchive(rc.Path(archive))
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			return 2
		}
		w = f
		closers = append(closers, f)
	} else {
		f, err := os.Create(rc.Path(archive))
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %s: Cannot create: %v\n", archive, err)
			return 1
		}
		w = f
		closers = append(closers, f)
	}
	switch compression {
	case "gzip":
		zw := gzip.NewWriter(w)
		w = zw
		closers = append([]io.Closer{zw}, closers...)
	case "xz":
		xw, err := xz.NewWriter(w)
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %s: %v\n", archive, err)
			return 1
		}
		w = xw
		closers = append([]io.Closer{xw}, closers...)
	}
	tw := tar.NewWriter(w)

	failed := false
	warned := map[string]bool{}
	for _, op := range operands {
		if err := addToArchive(rc, tw, base, op.name, verbose, vout, warned, op.excludes); err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			failed = true
		}
	}
	if err := tw.Close(); err != nil {
		fmt.Fprintf(rc.Err, "tar: %v\n", err)
		failed = true
	}
	for _, c := range closers {
		if err := c.Close(); err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// memberName converts an operand path (as the user typed it) into the
// name stored in the archive: forward slashes, no leading '/' or
// '../' (warned once each, GNU-style).
func memberName(rc *tool.RunContext, op string, warned map[string]bool) string {
	n := filepath.ToSlash(op)
	if strings.HasPrefix(n, "/") {
		if !warned["abs"] {
			fmt.Fprintln(rc.Err, "tar: Removing leading '/' from member names")
			warned["abs"] = true
		}
		n = strings.TrimLeft(n, "/")
	}
	for strings.HasPrefix(n, "../") {
		if !warned["dotdot"] {
			fmt.Fprintln(rc.Err, "tar: Removing leading '../' from member names")
			warned["dotdot"] = true
		}
		n = n[3:]
	}
	if n == "" {
		n = "."
	}
	return n
}

func addToArchive(rc *tool.RunContext, tw *tar.Writer, base, op string, verbose bool, vout io.Writer, warned map[string]bool, excludes []string) error {
	root := op
	if !filepath.IsAbs(op) {
		root = filepath.Join(base, op)
	}
	memberBase := memberName(rc, op, warned)

	return filepath.Walk(root, func(p string, info fs.FileInfo, err error) error {
		if err != nil {
			return fmt.Errorf("%s: Cannot stat: %w", p, err)
		}
		name := memberBase
		if rel, rerr := filepath.Rel(root, p); rerr == nil && rel != "." {
			rel = filepath.ToSlash(rel)
			if memberBase == "." {
				name = "./" + rel
			} else {
				name = path.Join(memberBase, rel)
			}
		}
		if excluded(name, excludes) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		var linkname string
		if info.Mode()&os.ModeSymlink != 0 {
			if linkname, err = os.Readlink(p); err != nil {
				return fmt.Errorf("%s: Cannot readlink: %w", p, err)
			}
		}
		hdr, err := tar.FileInfoHeader(info, linkname)
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		hdr.Name = name
		if info.IsDir() && !strings.HasSuffix(hdr.Name, "/") {
			hdr.Name += "/"
		}
		// Second-precision mtime, no atime/ctime: keeps the writer on
		// plain ustar for typical entries and the output deterministic.
		hdr.ModTime = hdr.ModTime.Truncate(time.Second)
		hdr.AccessTime = time.Time{}
		hdr.ChangeTime = time.Time{}

		switch {
		case info.Mode().IsRegular():
			f, err := os.Open(p)
			if err != nil {
				return fmt.Errorf("%s: Cannot open: %w", p, err)
			}
			if err := tw.WriteHeader(hdr); err != nil {
				f.Close()
				return err
			}
			if _, err := io.Copy(tw, f); err != nil {
				f.Close()
				return fmt.Errorf("%s: %w", p, err)
			}
			f.Close()
		case info.IsDir(), info.Mode()&os.ModeSymlink != 0:
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
		default:
			// Sockets, devices, fifos: GNU warns and skips sockets;
			// devices need privileged probing we don't do.
			fmt.Fprintf(rc.Err, "tar: %s: file type not supported by pure-Go tar; skipped\n", p)
			return nil
		}
		if verbose {
			fmt.Fprintln(vout, hdr.Name)
		}
		return nil
	})
}

// excluded applies GNU tar --exclude patterns to archive member names, rather
// than host paths. Default patterns are unanchored: each component-boundary
// suffix is considered, so "foo" matches both "top/foo" and "top/sub/foo".
// Wildcards may span slashes. A directory is also tested without its tar
// trailing slash so a match can prune the whole subtree.
func excluded(name string, patterns []string) bool {
	plain := strings.TrimSuffix(name, "/")
	for _, pattern := range patterns {
		if tarGlobSuffixMatch(pattern, name) || (plain != name && tarGlobSuffixMatch(pattern, plain)) {
			return true
		}
	}
	return false
}

func tarGlobSuffixMatch(pattern, name string) bool {
	if tarGlobMatch(pattern, name) {
		return true
	}
	for i := 0; i < len(name); i++ {
		if name[i] == '/' && tarGlobMatch(pattern, name[i+1:]) {
			return true
		}
	}
	return false
}

// tarGlobMatch is the small wildcard dialect needed by GNU --exclude: '*'
// matches any sequence (including '/'), '?' one byte, and bracket expressions
// accept GNU shell-style ! (as well as ^) negation.
func tarGlobMatch(pattern, name string) bool {
	for {
		if pattern == "" {
			return name == ""
		}
		switch pattern[0] {
		case '*':
			for len(pattern) > 0 && pattern[0] == '*' {
				pattern = pattern[1:]
			}
			if pattern == "" {
				return true
			}
			for i := 0; ; i++ {
				if tarGlobMatch(pattern, name[i:]) {
					return true
				}
				if i == len(name) {
					return false
				}
			}
		case '?':
			if name == "" {
				return false
			}
			pattern, name = pattern[1:], name[1:]
		case '[':
			matched, consumed, ok := tarBracketMatch(pattern, name)
			if !ok || !matched {
				return false
			}
			pattern, name = pattern[consumed:], name[1:]
		case '\\':
			if len(pattern) == 1 || name == "" || pattern[1] != name[0] {
				return false
			}
			pattern, name = pattern[2:], name[1:]
		default:
			if name == "" || pattern[0] != name[0] {
				return false
			}
			pattern, name = pattern[1:], name[1:]
		}
	}
}

func tarBracketMatch(pattern, name string) (matched bool, consumed int, ok bool) {
	if len(pattern) < 2 || pattern[0] != '[' || name == "" {
		return false, 0, false
	}
	i := 1
	negated := false
	if i < len(pattern) && (pattern[i] == '!' || pattern[i] == '^') {
		negated = true
		i++
	}
	haveMember := false
	for i < len(pattern) {
		if pattern[i] == ']' && haveMember {
			if negated {
				matched = !matched
			}
			return matched, i + 1, true
		}
		lo := pattern[i]
		if pattern[i] == '[' && i+1 < len(pattern) && pattern[i+1] == ':' {
			end := strings.Index(pattern[i+2:], ":]")
			if end >= 0 {
				end += i + 2
				class := pattern[i+2 : end]
				if !tarNamedClass(class) {
					return false, 0, false
				}
				haveMember = true
				if tarNamedClassContains(class, name[0]) {
					matched = true
				}
				i = end + 2
				continue
			}
		}
		if lo == '\\' && i+1 < len(pattern) {
			i++
			lo = pattern[i]
		}
		i++
		haveMember = true
		hi := lo
		if i+1 < len(pattern) && pattern[i] == '-' && pattern[i+1] != ']' {
			i++
			hi = pattern[i]
			if hi == '\\' && i+1 < len(pattern) {
				i++
				hi = pattern[i]
			}
			i++
		}
		if lo <= name[0] && name[0] <= hi {
			matched = true
		}
	}
	return false, 0, false
}

func tarNamedClass(class string) bool {
	switch class {
	case "alnum", "alpha", "ascii", "blank", "cntrl", "digit", "graph", "lower", "print", "punct", "space", "upper", "word", "xdigit":
		return true
	default:
		return false
	}
}

func tarNamedClassContains(class string, c byte) bool {
	return (class == "ascii" && c <= 0x7f) ||
		(class == "digit" && c >= '0' && c <= '9') ||
		(class == "xdigit" && ((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F'))) ||
		(class == "alpha" && ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z'))) ||
		(class == "alnum" && ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'))) ||
		(class == "lower" && c >= 'a' && c <= 'z') ||
		(class == "upper" && c >= 'A' && c <= 'Z') ||
		(class == "blank" && (c == ' ' || c == '\t')) ||
		(class == "space" && (c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f')) ||
		(class == "cntrl" && (c < 0x20 || c == 0x7f)) ||
		(class == "print" && c >= 0x20 && c <= 0x7e) ||
		(class == "graph" && c >= 0x21 && c <= 0x7e) ||
		(class == "punct" && ((c >= 0x21 && c <= 0x2f) || (c >= 0x3a && c <= 0x40) || (c >= 0x5b && c <= 0x60) || (c >= 0x7b && c <= 0x7e))) ||
		(class == "word" && ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'))
}

// ----------------------------------------------------------- list/extract

func doRead(rc *tool.RunContext, archive, base string, operands []string, compression string, verbose, extract, toStdout bool, strip int, asJSON bool) int {
	var r io.Reader
	if archive == "-" {
		if rc.In == nil {
			fmt.Fprintln(rc.Err, "tar: no stdin available for '-f -'")
			return 1
		}
		r = rc.In
	} else {
		f, err := os.Open(rc.Path(archive))
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %s: Cannot open: %v\n", archive, err)
			return 1
		}
		defer f.Close()
		r = f
	}

	// gzip and xz: explicit via -z/-J, or auto-detected by magic (GNU tar
	// recognizes compressed archives automatically when reading).
	br := bufio.NewReader(r)
	magic, _ := br.Peek(6)
	isGzip := len(magic) >= 2 && magic[0] == 0x1f && magic[1] == 0x8b
	isXZ := bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00})
	switch {
	case compression == "gzip" || (compression == "" && isGzip):
		zr, err := gzip.NewReader(br)
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %s: not in gzip format\n", archive)
			return 1
		}
		defer zr.Close()
		r = zr
	case compression == "xz" || (compression == "" && isXZ):
		xr, err := xz.NewReader(br)
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %s: not in xz format\n", archive)
			return 1
		}
		r = xr
	default:
		r = br
	}

	tr := tar.NewReader(r)
	matched := make([]bool, len(operands))
	failed := false
	var jsonBuf bytes.Buffer
	outWriter := rc.Out
	if asJSON {
		outWriter = &jsonBuf
	}
	lister := &verboseLister{out: outWriter}
	var dirs []dirFix

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			return 1
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			continue
		}
		if len(operands) > 0 && !matchMember(hdr.Name, operands, matched) {
			continue
		}

		if !extract {
			if asJSON || verbose {
				lister.print(hdr)
			} else {
				fmt.Fprintln(rc.Out, hdr.Name)
			}
			continue
		}

		name, ok := stripComponents(hdr.Name, strip)
		if !ok {
			continue // fewer components than --strip-components: GNU skips silently
		}
		if toStdout {
			// GNU -O: stdout carries member data, so the verbose name list
			// moves to stderr; only regular files have data to emit, and
			// nothing touches the filesystem.
			if verbose {
				fmt.Fprintln(rc.Err, hdr.Name)
			}
			if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA {
				if _, err := io.Copy(rc.Out, tr); err != nil {
					fmt.Fprintf(rc.Err, "tar: %s: %v\n", hdr.Name, err)
					failed = true
				}
			}
			continue
		}
		if verbose {
			fmt.Fprintln(rc.Out, hdr.Name)
		}
		if err := extractEntry(rc, tr, hdr, name, base, strip, &dirs); err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			failed = true
		}
	}

	// Directory modes/mtimes are applied after their contents exist;
	// reverse order fixes children before parents.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		os.Chmod(d.path, d.mode)
		os.Chtimes(d.path, d.mtime, d.mtime)
	}

	for i, op := range operands {
		if !matched[i] {
			fmt.Fprintf(rc.Err, "tar: %s: Not found in archive\n", op)
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(rc.Err, "tar: Exiting with failure status due to previous errors")
		return 1
	}
	if !extract && asJSON {
		out, err := tartv.Parse(jsonBuf.Bytes())
		if err != nil {
			fmt.Fprintf(rc.Err, "tar: %v\n", err)
			return 1
		}
		rc.Out.Write(out)
		return 0
	}
	return 0
}

// matchMember implements GNU member-operand selection: an operand
// names a member exactly, or (as a directory) everything beneath it.
func matchMember(name string, operands []string, matched []bool) bool {
	hit := false
	for i, op := range operands {
		opc := strings.TrimSuffix(filepath.ToSlash(op), "/")
		nc := strings.TrimSuffix(name, "/")
		if nc == opc || strings.HasPrefix(name, opc+"/") {
			matched[i] = true
			hit = true
		}
	}
	return hit
}

func stripComponents(name string, n int) (string, bool) {
	if n <= 0 {
		return name, true
	}
	trailing := strings.HasSuffix(name, "/")
	parts := strings.Split(strings.TrimSuffix(name, "/"), "/")
	if len(parts) <= n {
		return "", false
	}
	out := strings.Join(parts[n:], "/")
	if trailing {
		out += "/"
	}
	return out, true
}

type dirFix struct {
	path  string
	mode  fs.FileMode
	mtime time.Time
}

// securePath resolves member against dest and refuses anything that
// escapes it (absolute names, '..', Windows volume tricks). Security
// non-negotiable: traversal entries are an error, never extracted.
func securePath(dest, member string) (string, error) {
	n := strings.TrimSuffix(member, "/")
	if n == "" || n == "." {
		return "", fmt.Errorf("empty")
	}
	if strings.HasPrefix(n, "/") || filepath.IsAbs(filepath.FromSlash(n)) || filepath.VolumeName(filepath.FromSlash(n)) != "" {
		return "", fmt.Errorf("member name %q is absolute: refusing to extract outside the target directory", member)
	}
	target := filepath.Join(dest, filepath.FromSlash(n))
	rel, err := filepath.Rel(dest, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("member name %q escapes the target directory via '..': refusing to extract", member)
	}
	return target, nil
}

func extractEntry(rc *tool.RunContext, tr *tar.Reader, hdr *tar.Header, name, dest string, strip int, dirs *[]dirFix) error {
	target, err := securePath(dest, name)
	if err != nil {
		if err.Error() == "empty" {
			return nil // "./" and similar no-op entries
		}
		return err
	}
	mode := hdr.FileInfo().Mode()
	mtime := hdr.ModTime

	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := os.MkdirAll(target, 0o755); err != nil {
			return fmt.Errorf("%s: Cannot mkdir: %w", name, err)
		}
		*dirs = append(*dirs, dirFix{target, mode.Perm(), mtime})
		return nil

	case tar.TypeSymlink:
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fi, err := os.Lstat(target); err == nil && !fi.IsDir() {
			os.Remove(target)
		}
		if err := os.Symlink(filepath.FromSlash(hdr.Linkname), target); err != nil {
			if runtime.GOOS == "windows" {
				// Windows needs a privilege/developer mode for
				// symlinks: clear per-entry warning, keep going.
				fmt.Fprintf(rc.Err, "tar: %s: cannot create symlink to %q on windows (requires privilege); skipped\n", name, hdr.Linkname)
				return nil
			}
			return fmt.Errorf("%s: Cannot create symlink to %q: %w", name, hdr.Linkname, err)
		}
		return nil

	case tar.TypeLink:
		linkSrc, ok := stripComponents(hdr.Linkname, strip)
		if !ok {
			return fmt.Errorf("%s: hard link target %q was removed by --strip-components", name, hdr.Linkname)
		}
		src, err := securePath(dest, linkSrc)
		if err != nil {
			return fmt.Errorf("%s: hard link target %v", name, err)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if fi, err := os.Lstat(target); err == nil && !fi.IsDir() {
			os.Remove(target)
		}
		if err := os.Link(src, target); err != nil {
			return fmt.Errorf("%s: Cannot hard link to %q: %w", name, hdr.Linkname, err)
		}
		return nil

	case tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
		return fmt.Errorf("%s: special file type not supported by pure-Go tar", name)

	case tar.TypeReg:
		// fall through below
	default:
		fmt.Fprintf(rc.Err, "tar: %s: Unknown file type '%c', extracted as normal file\n", name, hdr.Typeflag)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if fi, err := os.Lstat(target); err == nil && !fi.IsDir() {
		os.Remove(target) // never write through a pre-existing symlink
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm())
	if err != nil {
		return fmt.Errorf("%s: Cannot open: %w", name, err)
	}
	if _, err := io.Copy(f, tr); err != nil {
		f.Close()
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	os.Chmod(target, mode.Perm()) // exact mode, not umask-filtered
	os.Chtimes(target, mtime, mtime)
	return nil
}

// ------------------------------------------------------------- -tv lines

// verboseLister prints GNU 'tar -tv' lines: permissions owner/group
// size date name. Like GNU, the owner/group+size column starts at
// width 18 and grows when an entry exceeds it.
type verboseLister struct {
	out      io.Writer
	ugswidth int
}

func (l *verboseLister) print(hdr *tar.Header) {
	if l.ugswidth == 0 {
		l.ugswidth = 18
	}
	owner := hdr.Uname
	if owner == "" {
		owner = strconv.Itoa(hdr.Uid)
	}
	group := hdr.Gname
	if group == "" {
		group = strconv.Itoa(hdr.Gid)
	}
	ug := owner + "/" + group

	var sizeStr string
	switch hdr.Typeflag {
	case tar.TypeChar, tar.TypeBlock:
		sizeStr = fmt.Sprintf("%d,%d", hdr.Devmajor, hdr.Devminor)
	default:
		sizeStr = strconv.FormatInt(hdr.Size, 10)
	}

	pad := l.ugswidth - len(ug) - len(sizeStr)
	if pad < 1 {
		pad = 1
		l.ugswidth = len(ug) + len(sizeStr) + 1
	}

	name := hdr.Name
	switch hdr.Typeflag {
	case tar.TypeSymlink:
		name += " -> " + hdr.Linkname
	case tar.TypeLink:
		name += " link to " + hdr.Linkname
	}

	fmt.Fprintf(l.out, "%s %s%s%s %s %s\n",
		permString(hdr), ug, strings.Repeat(" ", pad), sizeStr,
		hdr.ModTime.Local().Format("2006-01-02 15:04"), name)
}

func permString(hdr *tar.Header) string {
	var t byte
	switch hdr.Typeflag {
	case tar.TypeDir:
		t = 'd'
	case tar.TypeSymlink:
		t = 'l'
	case tar.TypeLink:
		t = 'h'
	case tar.TypeChar:
		t = 'c'
	case tar.TypeBlock:
		t = 'b'
	case tar.TypeFifo:
		t = 'p'
	default:
		t = '-'
	}
	m := hdr.Mode
	b := []byte{t, '-', '-', '-', '-', '-', '-', '-', '-', '-'}
	rwx := "rwxrwxrwx"
	for i := 0; i < 9; i++ {
		if m&(1<<uint(8-i)) != 0 {
			b[i+1] = rwx[i]
		}
	}
	// setuid/setgid/sticky, GNU/ls style
	if m&0o4000 != 0 {
		if b[3] == 'x' {
			b[3] = 's'
		} else {
			b[3] = 'S'
		}
	}
	if m&0o2000 != 0 {
		if b[6] == 'x' {
			b[6] = 's'
		} else {
			b[6] = 'S'
		}
	}
	if m&0o1000 != 0 {
		if b[9] == 'x' {
			b[9] = 't'
		} else {
			b[9] = 'T'
		}
	}
	return string(b)
}
