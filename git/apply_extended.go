package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
)

type applyChange struct {
	old, next string
	data      []byte
	mode      filemode.FileMode
	remove    bool
}

func nativeApply(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var check, cached, indexed, reverse, zero, stat, verbose bool
	strip := 1
	var patches []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--check":
			check = true
		case a == "--cached":
			cached = true
		case a == "--index":
			indexed = true
		case a == "-R" || a == "--reverse":
			reverse = true
		case a == "--binary":
			// Historical no-op.
		case a == "--unidiff-zero":
			zero = true
		case a == "--verbose" || a == "-v":
			verbose = true
		case a == "--stat":
			stat = true
		case a == "-p" && i+1 < len(args):
			i++
			var err error
			strip, err = strconv.Atoi(args[i])
			if err != nil || strip < 0 {
				return nil, fmt.Errorf("%w: -p %s", ErrUnsupported, args[i])
			}
		case strings.HasPrefix(a, "-p") && len(a) > 2:
			var err error
			strip, err = strconv.Atoi(a[2:])
			if err != nil || strip < 0 {
				return nil, fmt.Errorf("%w: %s", ErrUnsupported, a)
			}
		case a == "-" || !strings.HasPrefix(a, "-"):
			patches = append(patches, a)
		default:
			return nil, fmt.Errorf("%w: %s", ErrUnsupported, a)
		}
	}
	if cached && indexed {
		indexed = false
	}
	if len(patches) == 0 {
		patches = []string{"-"}
	}
	var files []applyFile
	for _, name := range patches {
		var raw []byte
		var err error
		if name == "-" {
			reader, ok := ctx.Value(commandInputKey{}).(io.Reader)
			if !ok {
				return nil, fmt.Errorf("%w: stdin", ErrUnsupported)
			}
			raw, err = io.ReadAll(reader)
		} else {
			path := name
			if !filepath.IsAbs(path) {
				path = filepath.Join(dir, path)
			}
			raw, err = os.ReadFile(path)
		}
		if err != nil {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: can't open patch '%s': %v\n", name, err)}, nil
		}

		parsed, err := parseApplyPatch(string(raw))
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				return nil, err
			}
			return &ExecResult{ExitCode: 128, Stderr: err.Error() + "\n"}, nil
		}
		if len(parsed) == 0 {
			return &ExecResult{ExitCode: 128, Stderr: "error: No valid patches in input (allow with \"--allow-empty\")\n"}, nil
		}
		if strip != 1 {
			for j := range parsed {
				if strip == 0 {
					if parsed[j].oldPath != "" {
						parsed[j].oldPath = parsed[j].rawOldPath
					}
					if parsed[j].newPath != "" {
						parsed[j].newPath = parsed[j].rawNewPath
					}
				} else {
					if parsed[j].oldPath != "" {
						parsed[j].oldPath = stripApplyComponents(parsed[j].oldPath, strip-1)
						if parsed[j].oldPath == "" {
							return &ExecResult{ExitCode: 128, Stderr: "error: git diff header lacks filename information\n"}, nil
						}
					}
					if parsed[j].newPath != "" {
						parsed[j].newPath = stripApplyComponents(parsed[j].newPath, strip-1)
						if parsed[j].newPath == "" {
							return &ExecResult{ExitCode: 128, Stderr: "error: git diff header lacks filename information\n"}, nil
						}
					}
				}
			}
		}
		files = append(files, parsed...)
	}
	if len(files) == 0 {
		return &ExecResult{ExitCode: 128, Stderr: "error: No valid patches in input (allow with \"--allow-empty\")\n"}, nil
	}
	for _, file := range files {
		if file.binary && len(file.blocks) == 0 {
			return &ExecResult{ExitCode: 128, Stderr: "error: No valid patches in input (allow with \"--allow-empty\")\n"}, nil
		}
	}
	if reverse {
		for i := range files {
			files[i] = reverseApplyFile(files[i])
		}
	}
	repo, err := openRepo(dir)
	root := dir
	idx := &index.Index{}
	var filter *eolFilter
	var workPrefix string
	if err != nil && (indexed || cached) {
		return nil, err
	}
	if err == nil {
		wt, err := repo.Worktree()
		if err != nil {
			return nil, err
		}
		root = wt.Filesystem.Root()
		if (indexed || cached) && !stat {
			unlock, err := lockWriteIndex(repo, wt)
			if err != nil {
				return nil, err
			}
			defer func() { unlock(!check && outcome != nil && outcome.ExitCode == 0, &returnErr) }()
		}
		idx, err = repo.Storer.Index()
		if err != nil {
			return nil, err
		}
		filter = newEOLFilter(repo, root)
		prefix := relToRepoRoot(root, dir, ".")
		if prefix != "." {
			prefix = filepath.ToSlash(prefix) + "/"
			workPrefix = prefix
			selected := files[:0]
			for _, f := range files {
				if f.traditional {
					if f.oldPath != "" {
						f.oldPath = prefix + f.oldPath
					}
					if f.newPath != "" {
						f.newPath = prefix + f.newPath
					}
				} else if !strings.HasPrefix(firstNonemptyApplyPath(f.newPath, f.oldPath), prefix) {
					continue
				}
				selected = append(selected, f)
			}
			files = selected
		}
	}
	dir = root
	if len(files) == 0 && !stat {
		return &ExecResult{}, nil
	}

	if stat {
		return applyStat(files)
	}
	removed := map[string]bool{}
	for _, f := range files {
		if f.oldPath != "" && f.oldPath != f.newPath && !f.copyFile {
			removed[f.oldPath] = true
		}
	}
	var names, writes []string
	var emptyDirs []string
	for _, f := range files {
		for _, p := range []string{f.oldPath, f.newPath} {
			if p != "" {
				names = append(names, p)
			}
		}
		if f.newPath != "" {
			writes = append(writes, f.newPath)
		}
	}
	if err := checkExtendedApplyPaths(repo, dir, files, names, writes); err != nil {
		var unsafe *unsafePathError
		if errors.As(err, &unsafe) {
			return &ExecResult{ExitCode: 128, Stderr: fmt.Sprintf("error: invalid path '%s'\n", unsafe.name)}, nil
		}
		return nil, err
	}
	if indexed || cached {
		remaining := &index.Index{}
		for _, entry := range idx.Entries {
			if !removed[entry.Name] {
				remaining.Entries = append(remaining.Entries, entry)
			}
		}
		paths := newIndexPathSet(remaining)
		for _, f := range files {
			if f.newPath != "" && f.newPath != f.oldPath {
				if res, e := paths.check(f.newPath); e != nil {
					return &ExecResult{ExitCode: 128, Stderr: e.Error() + "\n"}, nil
				} else if res != nil {
					return res, nil
				}
			}
		}
	}
	var messages strings.Builder
	var changes []applyChange
	lastWrite := map[string]int{}
	consumed := map[string]bool{}
	previous := map[string]applyChange{}
	for _, f := range files {

		old, next := f.oldPath, f.newPath
		path := firstNonemptyApplyPath(old, next)
		if path == "" {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: unrecognized input\n"}, nil
		}
		indexOld := old
		var entry *index.Entry
		if indexOld != "" {
			entry, _ = idx.Entry(indexOld)
		}
		prior, repeated := previous[old]
		if f.copyFile {
			repeated = false
		}
		if !f.copyFile && old != "" && consumed[old] && !repeated {
			return applyFailure(old, "No such file or directory"), nil
		}
		if verbose {
			fmt.Fprintf(&messages, "Checking patch %s...\n", path)
		}
		if entry != nil && entry.Stage != 0 && (indexed || cached) {
			return applyFailure(old, "does not exist in index"), nil
		}
		if old != "" && !repeated && entry == nil && (indexed || cached) {
			return applyFailure(old, "does not exist in index"), nil
		}
		var source []byte
		mode := filemode.Regular
		if repeated {
			source, mode = prior.data, prior.mode
		} else if entry != nil && (indexed || cached) {
			mode = canonicalEntryMode(entry.Mode)
			blob, berr := repo.BlobObject(entry.Hash)
			if berr != nil {
				return nil, berr
			}
			r, berr := blob.Reader()
			if berr != nil {
				return nil, berr
			}
			source, berr = io.ReadAll(r)
			r.Close()
			if berr != nil {
				return nil, berr
			}
		}
		if !cached && !repeated {
			if old != "" {
				full := filepath.Join(dir, filepath.FromSlash(old))
				info, statErr := os.Lstat(full)
				if statErr != nil {
					return applyFailure(old, "No such file or directory"), nil
				}
				var disk []byte
				if info.Mode()&os.ModeSymlink != 0 {
					link, e := os.Readlink(full)
					if e != nil {
						return nil, e
					}
					disk = []byte(link)
				} else {
					if !info.Mode().IsRegular() {
						return nil, fmt.Errorf("%w: non-regular patch source %s", ErrUnsupported, old)
					}
					disk, err = os.ReadFile(full)
					if err != nil {
						return nil, err
					}
					baseHash := plumbing.ZeroHash
					if entry != nil {
						baseHash = entry.Hash
					}
					if filter != nil {
						disk = filter.toGit(indexOld, disk, baseHash)
					}
				}
				if indexed && (plumbing.ComputeHash(plumbing.BlobObject, disk) != entry.Hash || applyDiskMode(info.Mode()) != mode) {
					return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: %s: does not match index\n", old)}, nil
				}
				if !indexed {
					source = disk
					mode = applyDiskMode(info.Mode())
				}
			}
		}
		if old != "" && mode != filemode.Symlink && (f.oldMode == "120000" || f.indexMode == "120000") {
			return applyFailure(old, "wrong type"), nil
		}
		if f.special && !indexed && !cached && !reverse && len(patches) > 0 && patches[0] != "-" {
			return nil, fmt.Errorf("%w: plain symlink patch", ErrUnsupported)
		}
		if _, occupied := previous[next]; next != "" && old != next && occupied {
			return applyFailure(next, "already exists in working directory"), nil
		}
		if next != "" && old != next && !removed[next] {
			if indexed || cached {
				if e, _ := idx.Entry(next); e != nil {
					return applyFailure(next, "already exists in index"), nil
				}
			}
			if !cached {
				full := filepath.Join(root, next)
				if info, e := os.Lstat(full); e == nil {
					if !info.IsDir() {
						return applyFailure(next, "already exists in working directory"), nil
					}
					dirs, vacated := applyVacatedDirectories(root, next, removed)
					if !vacated {
						return applyFailure(next, "already exists in working directory"), nil
					}
					emptyDirs = append(emptyDirs, dirs...)
				}
				for parent := filepath.Dir(next); parent != "."; parent = filepath.Dir(parent) {
					if info, e := os.Lstat(filepath.Join(root, parent)); e == nil && !info.IsDir() && !removed[parent] {

						return applyFailure(next, "already exists in working directory"), nil
					}
				}
			}
		}
		if workPrefix != "" && old != "" && old != next && !f.copyFile && !strings.HasPrefix(old, workPrefix) {
			return nil, fmt.Errorf("%w: rename from outside the current directory: %s", ErrUnsupported, old)
		}
		var result []byte
		failedLine := 1
		if f.binary {
			if f.oldHash != "" && strings.Trim(f.oldHash, "0") != "" && !strings.HasPrefix(plumbing.ComputeHash(plumbing.BlobObject, source).String(), f.oldHash) {
				currentHash := plumbing.ComputeHash(plumbing.BlobObject, source).String()
				return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: the patch applies to '%s' (%s), which does not match the current contents.\nerror: %s: patch does not apply\n", path, currentHash, path)}, nil
			}
			result, err = f.binaryResult(source, reverse)
			if err == nil && f.newHash != "" && strings.Trim(f.newHash, "0") != "" && !strings.HasPrefix(plumbing.ComputeHash(plumbing.BlobObject, result).String(), f.newHash) {
				err = fmt.Errorf("binary patch result hash mismatch")
			}
		} else {
			lines, newline := splitTextLines(string(source))
			var out []string
			var diagnostics *strings.Builder
			if verbose {
				diagnostics = &messages
			}
			emptySource := strings.HasPrefix(plumbing.ComputeHash(plumbing.BlobObject, nil).String(), f.oldHash)
			out, newline, failedLine, err = applyOneFile(lines, newline, f.hunks, zero, emptySource, diagnostics)
			result = []byte(joinTextLines(out, newline))
		}
		if err != nil {
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: patch failed: %s:%d\nerror: %s: patch does not apply\n", path, failedLine, path)}, nil
		}

		if next == "" && len(result) != 0 {
			return applyFailure(path, "patch does not apply"), nil
		}
		if f.newMode != "" {
			mode = parseApplyMode(f.newMode)
		}
		if !cached && mode == filemode.Symlink && next != "" && (len(result) == 0 || bytes.IndexByte(result, 0) >= 0) {
			return applyFailure(next, "invalid symlink target"), nil
		}
		if mode == filemode.Empty {
			return nil, ErrUnsupported
		}
		if filter != nil && next != "" && !cached {
			if err := filter.refuseConversion(next); err != nil {
				return &ExecResult{ExitCode: 128, Stderr: err.Error() + "\n"}, nil
			}
		}
		if f.copyFile {
			old = ""
		}
		change := applyChange{old: old, next: next, data: result, mode: mode, remove: next == ""}
		if old != "" && old != next {
			consumed[old] = true
			delete(previous, old)
			delete(lastWrite, old)
		}
		if next != "" {
			lastWrite[next] = len(changes)
		}
		changes = append(changes, change)
		if next != "" {
			previous[next] = change
		}
	}
	if check {
		return &ExecResult{Stderr: messages.String()}, nil
	}
	if indexed || cached {
		for _, change := range changes {
			if change.old != "" {
				_, _ = idx.Remove(change.old)
			}
		}
		for i, change := range changes {
			last, exists := lastWrite[change.next]
			if change.remove || !exists || last != i {
				continue
			}
			name := change.next
			obj := repo.Storer.NewEncodedObject()
			obj.SetType(plumbing.BlobObject)
			obj.SetSize(int64(len(change.data)))
			w, err := obj.Writer()
			if err != nil {
				return nil, err
			}
			if _, err = w.Write(change.data); err != nil {
				w.Close()
				return nil, err
			}
			if err = w.Close(); err != nil {
				return nil, err
			}
			hash, err := repo.Storer.SetEncodedObject(obj)
			if err != nil {
				return nil, err
			}
			e, _ := idx.Entry(name)
			if e == nil {
				e = idx.Add(name)
			}
			e.Mode = change.mode
			e.Hash = hash
		}
		idx.Cache = nil
		if err := repo.Storer.SetIndex(idx); err != nil {
			return nil, err
		}
	}
	if !cached {
		for _, change := range changes {
			if change.old != "" && (change.remove || change.old != change.next) {
				if _, e := os.Lstat(filepath.Join(root, change.old)); os.IsNotExist(e) {
					continue
				}
				if err := removeTracked(dir, change.old); err != nil {
					return nil, err
				}
			}
		}
		for i := len(emptyDirs) - 1; i >= 0; i-- {
			if e := os.Remove(emptyDirs[i]); e != nil && !os.IsNotExist(e) {
				return nil, e
			}
		}
		for i, change := range changes {
			last, exists := lastWrite[change.next]
			if change.remove || !exists || last != i {
				continue
			}
			name := change.next
			if change.mode == filemode.Symlink && !linksDisabled(repo) {
				full, err := prepareWrite(dir, name)
				if err != nil {
					return nil, err
				}
				if err := os.Symlink(string(change.data), full); err != nil {
					return nil, err
				}
			} else {
				data := change.data
				if filter != nil && change.mode != filemode.Symlink {
					data = filter.toWorktree(name, data)
				}
				full, e := prepareWrite(root, name)
				if e != nil {
					return nil, e
				}
				perm := os.FileMode(0666)
				if change.mode == filemode.Executable {
					perm = 0777
				}
				if e = os.WriteFile(full, data, perm); e != nil {
					return nil, e
				}
			}
		}
	}
	if verbose {
		for _, f := range files {
			fmt.Fprintf(&messages, "Applied patch %s cleanly.\n", firstNonemptyApplyPath(f.newPath, f.oldPath))
		}
	}
	return &ExecResult{Stderr: messages.String()}, nil
}

func applyFailure(path, why string) *ExecResult {
	return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: %s: %s\n", path, why)}
}

func applyDiskMode(m os.FileMode) filemode.FileMode {
	if m&os.ModeSymlink != 0 {
		return filemode.Symlink
	}
	if m&0111 != 0 {
		return filemode.Executable
	}
	return filemode.Regular
}

func parseApplyMode(m string) filemode.FileMode {
	switch m {
	case "100644":
		return filemode.Regular
	case "100755":
		return filemode.Executable
	case "120000":
		return filemode.Symlink
	default:
		return filemode.Empty
	}
}

func stripApplyComponents(path string, count int) string {
	for range count {
		_, rest, ok := strings.Cut(path, "/")
		if !ok {
			return ""
		}
		path = rest
	}
	return path
}

func reverseApplyFile(f applyFile) applyFile {
	f.oldPath, f.newPath = f.newPath, f.oldPath
	f.oldMode, f.newMode = f.newMode, f.oldMode
	f.oldHash, f.newHash = f.newHash, f.oldHash
	for i := range f.hunks {
		h := &f.hunks[i]
		h.oldCount, h.newCount = h.newCount, h.oldCount
		h.oldStart, h.newStart = h.newStart, h.oldStart
		h.noNewlineNew, h.noNewlineOld = h.noNewlineOld, h.noNewlineNew
		for j := range h.ops {
			if h.ops[j].kind == '+' {
				h.ops[j].kind = '-'
			} else if h.ops[j].kind == '-' {
				h.ops[j].kind = '+'
			}
		}
	}
	return f
}

func checkExtendedApplyPaths(repo *gogit.Repository, dir string, files []applyFile, names, writes []string) error {
	links := make(map[string]bool)
	for _, f := range files {
		if f.special || f.oldMode == "120000" || f.newMode == "120000" {
			links[f.oldPath], links[f.newPath] = true, true
		}
	}
	for _, name := range names {
		if err := checkPatchPaths(repo, dir, []string{name}, nil); err != nil {
			var unsafe *unsafePathError
			if !(links[name] && errors.As(err, &unsafe) && errors.Is(unsafe.cause, errPathIsSymlink) && symlinkedParent(dir, name) == "") {
				return err
			}
		}
	}
	if name, file := fileAndDirectory(dir, writes); name != "" {
		return &unsafePathError{name: name, cause: fmt.Errorf("%q is also a file", file)}
	}
	return nil
}

func applyVacatedDirectories(root, name string, removed map[string]bool) ([]string, bool) {
	var dirs []string
	err := filepath.WalkDir(filepath.Join(root, name), func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			dirs = append(dirs, p)
		} else {
			rel, e := filepath.Rel(root, p)
			if e != nil {
				return e
			}
			if !removed[filepath.ToSlash(rel)] {
				return fmt.Errorf("occupied")
			}
		}
		return nil
	})
	return dirs, err == nil
}

func applyStat(files []applyFile) (*ExecResult, error) {
	type row struct {
		name           string
		added, deleted int
		binary         bool
	}
	var rows []row
	width, ins, del := 0, 0, 0
	for _, f := range files {

		n := f.newPath
		if n == "" {
			n = f.oldPath
		}
		r := row{name: quotePath(n, false), binary: f.binary}
		for _, h := range f.hunks {
			for _, op := range h.ops {
				switch op.kind {
				case '+':
					r.added++
				case '-':
					r.deleted++
				}
			}
		}
		width = max(width, len(r.name))
		rows = append(rows, r)
		ins += r.added
		del += r.deleted
	}
	var out strings.Builder
	for _, r := range rows {
		if r.binary {
			fmt.Fprintf(&out, " %-*s |  Bin\n", width, r.name)
			continue
		}
		if width+r.added+r.deleted > 68 {
			return nil, fmt.Errorf("%w: --stat for wide patches", ErrUnsupported)
		}
		fmt.Fprintf(&out, " %-*s | %4d %s%s\n", width, r.name, r.added+r.deleted, strings.Repeat("+", r.added), strings.Repeat("-", r.deleted))
	}
	out.WriteString(renderShortStat(len(files), ins, del))
	return &ExecResult{Stdout: out.String()}, nil
}

func firstNonemptyApplyPath(next, old string) string {
	if next != "" {
		return next
	}
	return old
}
