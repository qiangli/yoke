package git

import (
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

func nativeApplyExtended(ctx context.Context, dir string, args []string) (outcome *ExecResult, returnErr error) {
	var check, cached, indexed, reverse, binary bool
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
			binary = true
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
	_ = binary // Git accepts this historical no-op switch.
	if cached && indexed {
		indexed = false
	}
	if len(patches) == 0 {
		patches = []string{"-"}
	}
	var files []applyFile
	var binaryBodies []string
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
		if len(raw) == 0 {
			continue
		}
		parsed, err := parseApplyPatch(string(raw))
		if err != nil {
			if errors.Is(err, ErrUnsupported) {
				return nil, err
			}
			return &ExecResult{ExitCode: 128, Stderr: "fatal: unrecognized input\n"}, nil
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
					}
					if parsed[j].newPath != "" {
						parsed[j].newPath = stripApplyComponents(parsed[j].newPath, strip-1)
					}
				}
			}
		}
		files = append(files, parsed...)
		binaryBodies = append(binaryBodies, splitApplyBinaryBodies(string(raw))...)
	}
	if len(files) == 0 {
		return &ExecResult{ExitCode: 128, Stderr: "error: No valid patches in input (allow with \"--allow-empty\")\n"}, nil
	}
	for _, file := range files {
		if file.binary && len(binaryBodies) == 0 {
			return &ExecResult{ExitCode: 128, Stderr: "error: No valid patches in input (allow with \"--allow-empty\")\n"}, nil
		}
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
	// Patch paths are rooted at the worktree even when the command is run
	// from a subdirectory. Patch file operands were resolved above using cwd.
	dir = root
	idx, err := repo.Storer.Index()
	if err != nil {
		return nil, err
	}
	filter := newEOLFilter(repo, root)
	var names, writes []string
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
	var changes []applyChange
	seen := make(map[string]bool)
	binAt := 0
	for _, f := range files {
		if reverse {
			f = reverseApplyFile(f)
		}
		old, next := f.oldPath, f.newPath
		path := next
		if path == "" {
			path = old
		}
		if path == "" {
			return &ExecResult{ExitCode: 128, Stderr: "fatal: unrecognized input\n"}, nil
		}
		if seen[path] {
			return nil, ErrUnsupported
		}
		seen[path] = true
		indexOld := ""
		if old != "" {
			indexOld = filepath.ToSlash(relToRepoRoot(root, dir, old))
		}
		var entry *index.Entry
		if indexOld != "" {
			entry, _ = idx.Entry(indexOld)
		}
		if old != "" && entry == nil && (indexed || cached) {
			return applyFailure(path, "No such file or directory"), nil
		}
		var source []byte
		mode := filemode.Regular
		if entry != nil {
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
		if !cached {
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
					disk, err = os.ReadFile(full)
					if err != nil {
						return nil, err
					}
					baseHash := plumbing.ZeroHash
					if entry != nil {
						baseHash = entry.Hash
					}
					disk = filter.toGit(indexOld, disk, baseHash)
				}
				if indexed && (plumbing.ComputeHash(plumbing.BlobObject, disk) != entry.Hash || applyDiskMode(info.Mode()) != mode) {
					return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: %s: does not match index\n", old)}, nil
				}
				if !indexed {
					source = disk
					mode = applyDiskMode(info.Mode())
				}
			} else if next != "" {
				if _, e := os.Lstat(filepath.Join(dir, filepath.FromSlash(next))); e == nil {
					return applyFailure(next, "already exists in working directory"), nil
				}
			}
		}
		if old == "" && next != "" {
			if e, _ := idx.Entry(filepath.ToSlash(relToRepoRoot(root, dir, next))); e != nil {
				return applyFailure(next, "already exists in index"), nil
			}
		}
		var result []byte
		if f.binary {
			if f.oldHash != "" && strings.Trim(f.oldHash, "0") != "" && !strings.HasPrefix(plumbing.ComputeHash(plumbing.BlobObject, source).String(), f.oldHash) {
				currentHash := plumbing.ComputeHash(plumbing.BlobObject, source).String()
				return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: the patch applies to '%s' (%s), which does not match the current contents.\nerror: %s: patch does not apply\n", path, currentHash, path)}, nil
			}
			if binAt >= len(binaryBodies) {
				return &ExecResult{ExitCode: 128, Stderr: "fatal: unrecognized input\n"}, nil
			}
			result, err = applyBinaryBody(binaryBodies[binAt], source, reverse)
			binAt++
			if err == nil && f.newHash != "" && strings.Trim(f.newHash, "0") != "" && !strings.HasPrefix(plumbing.ComputeHash(plumbing.BlobObject, result).String(), f.newHash) {
				err = fmt.Errorf("binary patch result hash mismatch")
			}
		} else {
			lines, newline := splitTextLines(string(source))
			var out []string
			out, newline, err = applyOneFile(lines, newline, f.hunks)
			result = []byte(joinTextLines(out, newline))
		}
		if err != nil {
			line := 1
			if len(f.hunks) > 0 {
				line = f.hunks[0].oldStart
			}
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: patch failed: %s:%d\nerror: %s: patch does not apply\n", path, line, path)}, nil
		}
		if next == "" && len(result) != 0 {
			return applyFailure(path, "patch does not apply"), nil
		}
		if f.newMode != "" {
			mode = parseApplyMode(f.newMode)
		}
		if mode == filemode.Empty {
			return nil, ErrUnsupported
		}
		changes = append(changes, applyChange{old: old, next: next, data: result, mode: mode, remove: next == ""})
	}
	if check {
		return &ExecResult{}, nil
	}
	if indexed || cached {
		unlock, err := lockWriteIndex(repo, wt)
		if err != nil {
			return nil, err
		}
		defer func() { unlock(outcome != nil && outcome.ExitCode == 0, &returnErr) }()
		for _, change := range changes {
			if change.old != "" {
				_, _ = idx.Remove(filepath.ToSlash(relToRepoRoot(root, dir, change.old)))
			}
			if change.remove {
				continue
			}
			name := filepath.ToSlash(relToRepoRoot(root, dir, change.next))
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
			e := idx.Add(name)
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
				if err := removeTracked(dir, change.old); err != nil {
					return nil, err
				}
			}
		}
		for _, change := range changes {
			if change.remove {
				continue
			}
			name := change.next
			if change.mode == filemode.Symlink {
				if change.old == change.next && change.old != "" {
					if err := removeTracked(dir, name); err != nil {
						return nil, err
					}
				}
				full, err := prepareWrite(dir, name)
				if err != nil {
					return nil, err
				}
				if err := os.Symlink(string(change.data), full); err != nil {
					return nil, err
				}
			} else {
				data := filter.toWorktree(filepath.ToSlash(relToRepoRoot(root, dir, name)), change.data)
				if err := writeFile(dir, name, data); err != nil {
					return nil, err
				}
				perm := os.FileMode(0644)
				if change.mode == filemode.Executable {
					perm = 0755
				}
				if err := os.Chmod(filepath.Join(dir, filepath.FromSlash(name)), perm); err != nil {
					return nil, err
				}
			}
		}
	}
	return &ExecResult{}, nil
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
