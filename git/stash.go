package git

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/storer"
)

// Older native stashes lived in a private JSON file. Keep them readable
// and poppable after new pushes moved to refs/stash.
// stashFile is one snapshotted path.
type stashFile struct {
	Path    string `json:"path"`
	Deleted bool   `json:"deleted"`
	Content string `json:"content"` // base64 worktree bytes
}

// stashEntry is one stack item.
type stashEntry struct {
	ID      string      `json:"id"`
	Base    string      `json:"base"` // HEAD hash at push time
	Message string      `json:"message"`
	Created time.Time   `json:"created"`
	Files   []stashFile `json:"files"`
}

func stashStackPath(mainGit string) string {
	return filepath.Join(mainGit, "bashy-stash", "stack.json")
}

func loadStashStack(mainGit string) ([]stashEntry, error) {
	raw, err := os.ReadFile(stashStackPath(mainGit))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []stashEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func saveStashStack(mainGit string, stack []stashEntry) error {
	if err := os.MkdirAll(filepath.Join(mainGit, "bashy-stash"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(stack, "", "  ")
	if err != nil {
		return err
	}
	tmp := stashStackPath(mainGit) + ".tmp"
	f, release, err := filesystem.CreateOwnedFile(tmp, 0644)
	if err != nil {
		return err
	}
	defer release()
	_, err = f.Write(append(raw, '\n'))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, stashStackPath(mainGit))
}

func nativeStash(ctx context.Context, dir string, args []string) (*ExecResult, error) {
	sub := "push"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}
	switch sub {
	case "push":
		return stashPush(ctx, dir, rest)
	case "pop", "apply", "drop", "show", "clear":
		return stashAction(dir, sub, rest)
	case "list":
		format := "%gd: %gs"
		if len(rest) == 1 && strings.HasPrefix(rest[0], "--format=") {
			format = strings.TrimPrefix(rest[0], "--format=")
		} else if len(rest) == 2 && rest[0] == "--format" {
			format = rest[1]
		} else if len(rest) != 0 {
			return nil, ErrUnsupported
		}
		return stashList(dir, format)
	default:
		// Branch, store and create are outside the supported forms.
		return nil, ErrUnsupported
	}
}

func unindexPath(repo *gogit.Repository, path string) error {
	idx, err := repo.Storer.Index()
	if err != nil {
		return err
	}
	_, _ = idx.Remove(path)
	ist, ok := repo.Storer.(storer.IndexStorer)
	if !ok {
		return fmt.Errorf("stash: index not writable")
	}
	return ist.SetIndex(idx)
}

// headFileContent returns the HEAD blob bytes for path, or nil when path
// is not in HEAD.
func headFileContent(head *object.Commit, path string) ([]byte, error) {
	f, err := head.File(path)
	if err != nil {
		return nil, nil
	}
	s, err := f.Contents()
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// parseStashRef parses "" (latest) or "stash@{n}".
func parseStashRef(args []string) (int, error) {
	if len(args) == 0 {
		return 0, nil
	}
	if len(args) != 1 {
		return 0, fmt.Errorf("bad ref")
	}
	s := strings.TrimPrefix(args[0], "refs/")
	if n, err := strconv.Atoi(s); err == nil && n >= 0 && strings.TrimLeft(s, "0123456789") == "" {
		return n, nil
	}
	if rest, ok := strings.CutPrefix(s, "stash@{"); ok {
		if !strings.HasSuffix(rest, "}") {
			return 0, fmt.Errorf("bad ref")
		}
		n, err := strconv.Atoi(strings.TrimSuffix(rest, "}"))
		if err != nil || n < 0 {
			return 0, fmt.Errorf("bad ref")
		}
		return n, nil
	}
	return 0, fmt.Errorf("bad ref")
}

func stashAction(dir, sub string, args []string) (*ExecResult, error) {
	quiet, mode := false, "--stat"
	var operands []string
	for _, a := range args {
		switch {
		case (a == "-q" || a == "--quiet") && (sub == "apply" || sub == "drop" || sub == "pop"):
			quiet = true
		case sub == "show" && (a == "--stat" || a == "--name-only" || a == "--name-status" || a == "--numstat" || a == "--shortstat"):
			mode = a
		case sub == "show" && (a == "-p" || a == "--patch"):
			mode = "patch"
		case sub == "clear" || strings.HasPrefix(a, "-"):
			return nil, ErrUnsupported
		default:
			operands = append(operands, a)
		}
	}
	if len(operands) == 1 && (operands[0] == "stash" || operands[0] == "refs/stash") {
		if sub == "pop" || sub == "drop" {
			return &ExecResult{ExitCode: 1, Stderr: fmt.Sprintf("error: %s is not a stash reflog entry\n", operands[0])}, nil
		}
		operands = nil
	}
	n, err := parseStashRef(operands)
	if err != nil {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	_, mainGit, err := mainGitDir(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	stack, err := loadStashStack(mainGit)
	if err != nil {
		return nil, ErrUnsupported
	}
	records, err := readStashLog(repo, mainGit)
	if err != nil {
		return nil, err
	}
	if sub == "clear" {
		if len(stack) != 0 {
			return nil, ErrUnsupported
		}
		if len(records) != 0 {
			return &ExecResult{}, writeStashLog(repo, mainGit, records, nil)
		}
		return &ExecResult{}, nil
	}
	if n < len(records) {
		label := fmt.Sprintf("refs/stash@{%d}", n)
		if len(operands) == 1 && strings.Contains(operands[0], "@{") {
			label = operands[0]
		}
		switch sub {
		case "pop", "apply":
			return applyStashCommit(repo, dir, mainGit, records, n, label, sub == "pop", quiet)
		case "show":
			return showStashCommit(repo, records[len(records)-1-n].hash, mode)
		case "drop":
			return dropStashCommit(repo, mainGit, records, n, label, quiet)
		}
	}
	if n < len(records)+len(stack) && (sub != "pop" || quiet) {
		return nil, ErrUnsupported
	}
	n -= len(records)
	if n >= len(stack) {
		if n == 0 && len(records)+len(stack) == 0 {
			return &ExecResult{Stderr: "No stash entries found.\n", ExitCode: 1}, nil
		}
		return &ExecResult{Stderr: fmt.Sprintf("error: log for 'stash' only has %d entries\n", len(records)+len(stack)), ExitCode: 128}, nil
	}
	// Stack file is oldest-first; stash@{0} is the latest.
	entry := stack[len(stack)-1-n]

	w, err := repo.Worktree()
	if err != nil {
		return nil, ErrUnsupported
	}
	headRef, herr := repo.Head()
	if herr != nil {
		return nil, ErrUnsupported
	}
	head, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return nil, ErrUnsupported
	}
	root := w.Filesystem.Root()
	var names, writes []string
	for _, f := range entry.Files {
		if nestedWorktreePath(root, f.Path) {
			return nil, ErrUnsupported
		}
		names = append(names, f.Path)
		if !f.Deleted {
			writes = append(writes, f.Path)
		}
	}
	if err := checkPatchPaths(repo, root, names, writes); err != nil {
		if res, ok := unsafePathResult(err); ok {
			return res, nil
		}
		return nil, ErrUnsupported
	}

	// Two-phase: check every file for overlap first so a conflict
	// applies nothing (real git keeps the worktree usable + the entry).
	var conflicts []string
	filter := newEOLFilter(repo, root)
	for _, f := range entry.Files {
		full := filepath.Join(root, filepath.FromSlash(f.Path))
		current, rerr := os.ReadFile(full)
		currentMissing := os.IsNotExist(rerr)
		if rerr != nil && !currentMissing {
			return nil, ErrUnsupported
		}
		headBytes, herr := headFileContent(head, f.Path)
		if herr != nil {
			return nil, ErrUnsupported
		}
		var stashed []byte
		if !f.Deleted {
			stashed, err = base64.StdEncoding.DecodeString(f.Content)
			if err != nil {
				return nil, ErrUnsupported
			}
		}
		pristine := currentMissing && headBytes == nil ||
			!currentMissing && headBytes != nil && string(filter.toGit(f.Path, current, plumbing.ComputeHash(plumbing.BlobObject, headBytes))) == string(headBytes)
		already := f.Deleted && currentMissing ||
			!f.Deleted && !currentMissing && string(current) == string(stashed)
		if !pristine && !already {
			conflicts = append(conflicts, f.Path)
		}
	}
	if len(conflicts) > 0 {
		var b strings.Builder
		b.WriteString("error: Your local changes to the following files would be overwritten by merge:\n")
		for _, c := range conflicts {
			b.WriteString("\t" + c + "\n")
		}
		b.WriteString("Please commit your changes or stash them before you merge.\nAborting\n")
		return &ExecResult{Stderr: b.String(), ExitCode: 1}, nil
	}

	err = withLockedIndexBatch(repo, w, func() error {
		idx, err := repo.Storer.Index()
		if err != nil {
			return err
		}
		before, beforeMode := indexSnapshot(repo), indexModes(repo)
		for _, f := range entry.Files {
			if f.Deleted {
				if err := removeTracked(root, f.Path); err != nil {
					return ErrUnsupported
				}
				_, _ = idx.Remove(f.Path)
				continue
			}
			stashed, _ := base64.StdEncoding.DecodeString(f.Content)
			if err := writeFile(root, f.Path, stashed); err != nil {
				return ErrUnsupported
			}
			if err := w.StageFile(idx, f.Path); err != nil {
				return ErrUnsupported
			}
		}

		idx.Cache = nil
		if err := repo.Storer.SetIndex(idx); err != nil {
			return err
		}
		if err := finishAdd(repo, root, before, beforeMode); err != nil {
			return ErrUnsupported
		}

		return nil
	})
	if err != nil {
		return nil, err
	}
	stack = append(stack[:len(stack)-1-n], stack[len(stack)-n:]...)
	if err := saveStashStack(mainGit, stack); err != nil {
		return nil, ErrUnsupported
	}
	ref := "stash@{0}"
	if n > 0 {
		ref = fmt.Sprintf("stash@{%d}", n)
	}
	return &ExecResult{Stdout: fmt.Sprintf("Dropped %s (%s)\n", ref, entry.ID)}, nil
}

func stashList(dir, format string) (*ExecResult, error) {
	_, mainGit, err := mainGitDir(dir)
	if err != nil {
		return nil, ErrUnsupported
	}
	stack, err := loadStashStack(mainGit)
	if err != nil {
		return nil, ErrUnsupported
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	records, err := readStashLog(repo, mainGit)
	if err != nil {
		return nil, err
	}
	if format == "" {
		return &ExecResult{}, nil
	}
	var b strings.Builder
	render := func(n int, message string, hash plumbing.Hash) error {
		format := format
		label := fmt.Sprintf("stash@{%d}", n)
		for {
			text, token, ok := strings.Cut(format, "%")
			b.WriteString(text)
			if !ok {
				b.WriteByte('\n')
				return nil
			}
			var size int
			switch {
			case strings.HasPrefix(token, "gd"):
				b.WriteString(label)
				size = 2
			case strings.HasPrefix(token, "gD"):
				b.WriteString("refs/" + label)
				size = 2
			case strings.HasPrefix(token, "gs"):
				b.WriteString(message)
				size = 2
			case strings.HasPrefix(token, "H") && !hash.IsZero():
				b.WriteString(hash.String())
				size = 1
			case strings.HasPrefix(token, "n"):
				b.WriteByte('\n')
				size = 1
			case strings.HasPrefix(token, "%"):
				b.WriteByte('%')
				size = 1
			default:
				return ErrUnsupported
			}
			format = token[size:]
		}
	}
	for i := len(records) - 1; i >= 0; i-- {
		if err := render(len(records)-1-i, records[i].message, records[i].hash); err != nil {
			return nil, err
		}
	}
	for i := len(stack) - 1; i >= 0; i-- {
		if err := render(len(records)+len(stack)-1-i, stack[i].Message, plumbing.ZeroHash); err != nil {
			return nil, err
		}
	}
	return &ExecResult{Stdout: b.String()}, nil
}
