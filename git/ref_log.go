package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// lockRefLog prepares the next log contents without replacing the live log.
// A ref update can therefore detect an obstructed log before moving the ref.
func lockRefLog(ctx context.Context, repo *gogit.Repository, base string, name plumbing.ReferenceName, old, new plumbing.Hash, message string) (commit, cleanup func() error, err error) {
	publish, cleanup, err := prepareRefLog(ctx, repo, base, name, old, message)
	if err != nil {
		return nil, nil, err
	}
	return func() error { return publish(new) }, cleanup, nil
}

func prepareRefLog(ctx context.Context, repo *gogit.Repository, base string, name plumbing.ReferenceName, old plumbing.Hash, message string) (commit func(plumbing.Hash) error, cleanup func() error, err error) {

	noOp := func() error { return nil }
	rel := "logs/" + name.String()
	path := filepath.Join(base, filepath.FromSlash(rel))
	if symlinkedParent(base, rel) != "" {
		return nil, nil, ErrUnsupported
	}
	info, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, err
	}
	if err == nil && !info.Mode().IsRegular() {
		return nil, nil, ErrUnsupported
	}
	if os.IsNotExist(err) {
		cfg, err := repo.Config()
		if err != nil {
			return nil, nil, err
		}
		setting := cfg.Raw.Section("core").Option("logallrefupdates")
		if wt, e := repo.Worktree(); e == nil {
			setting, _, err = ConfigGetWithContext(ctx, wt.Filesystem.Root(), "core.logallrefupdates")
			if err != nil {
				return nil, nil, err
			}
		} else if cfg.Core.IsBare && setting == "" {
			setting = "false"
		}
		switch strings.ToLower(setting) {
		case "always":
		case "", "true", "yes", "on", "1":
			if name != plumbing.HEAD && !name.IsBranch() && !name.IsRemote() && !strings.HasPrefix(name.String(), "refs/notes/") {
				return func(plumbing.Hash) error { return nil }, noOp, nil
			}
		case "false", "no", "off", "0":
			return func(plumbing.Hash) error { return nil }, noOp, nil
		default:
			return nil, nil, ErrUnsupported
		}
	}
	_, who, err := commitIdentities(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	var entry strings.Builder

	if err := who.Encode(&entry); err != nil {
		return nil, nil, err
	}
	if msg := strings.Join(strings.Fields(message), " "); msg != "" {
		entry.WriteByte('\t')
		entry.WriteString(msg)
	}
	entry.WriteByte('\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, nil, err
	}
	release, err := filesystem.ReserveFile(path)
	if err != nil {
		return nil, nil, err
	}
	cleanup = func() error { release(); return nil }
	commit = func(new plumbing.Hash) error {
		log, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0666)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(log, "%s %s %s", old, new, entry.String())
		return errors.Join(err, log.Close())
	}
	return commit, cleanup, nil
}

// Prepare both logs before touching the index or worktree. The commit ID can
// be supplied later, when the storage layer has locked the destination ref.
func prepareHeadLogs(ctx context.Context, repo *gogit.Repository, dir, message string) (func(), error) {
	storage, ok := repoFilesystemStorage(repo.Storer)
	if !ok {
		return nil, ErrUnsupported
	}
	root, common, err := mainGitDir(dir)
	if err != nil {
		return nil, err
	}
	admin, err := resolveGitDir(root)
	if err != nil {
		return nil, err
	}
	dest, ref, err := refDestination(repo, plumbing.HEAD, "")
	if err != nil {
		return nil, err
	}
	var old plumbing.Hash
	if ref != nil {
		old = ref.Hash()
	}
	head, releaseHead, err := prepareRefLog(ctx, repo, admin, plumbing.HEAD, old, message)
	if err != nil {
		return nil, err
	}
	branch := func(plumbing.Hash) error { return nil }
	releaseBranch := func() error { return nil }
	if dest != plumbing.HEAD {
		branch, releaseBranch, err = prepareRefLog(ctx, repo, common, dest, old, message)
		if err != nil {
			releaseHead()
			return nil, err
		}
	}
	storage.BeforeTipUpdate = func(ref *plumbing.Reference) error {
		if ref.Name() != dest || ref.Type() != plumbing.HashReference {
			return nil
		}
		if ref.Hash() != old {
			if err := branch(ref.Hash()); err != nil {
				return err
			}
		}
		return head(ref.Hash())
	}
	return func() { storage.BeforeTipUpdate = nil; releaseBranch(); releaseHead() }, nil
}

func nativeReflog(_ context.Context, dir string, args []string) (*ExecResult, error) {
	return showReflog(dir, args, false)
}
func showReflog(dir string, args []string, full bool) (*ExecResult, error) {
	if len(args) > 0 && args[0] == "show" {
		args = args[1:]
	}
	name := "HEAD"
	format := ""
	limit := -1
	for _, arg := range args {
		switch {
		case strings.HasPrefix(arg, "--format="):
			format = strings.TrimPrefix(arg, "--format=")
			if format != "%gs" && format != "%s" && format != "%H" {
				return nil, ErrUnsupported
			}
		case len(arg) > 1 && arg[0] == '-' && arg[1] >= '0' && arg[1] <= '9':
			n, e := strconv.Atoi(arg[1:])
			if e != nil {
				return nil, ErrUnsupported
			}
			limit = n
		case strings.HasPrefix(arg, "-") || name != "HEAD":
			return nil, ErrUnsupported
		default:
			name = arg
		}
	}
	repo, err := openRepo(dir)
	if err != nil {
		return nil, err
	}
	if name != "HEAD" && plumbing.NewBranchReferenceName(name).Validate() != nil {
		return nil, ErrUnsupported
	}
	ref, err := repo.Reference(plumbing.ReferenceName(name), false)
	if err != nil {
		ref, err = repo.Reference(plumbing.NewBranchReferenceName(name), false)
	}
	if err != nil {
		return nil, err
	}
	if !validWritableRef(ref.Name()) {
		return nil, ErrUnsupported
	}
	root, base, err := mainGitDir(dir)
	if err != nil {
		return nil, err
	}
	if ref.Name() == plumbing.HEAD {
		base, err = resolveGitDir(root)
		if err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(filepath.Join(base, "logs", ref.Name().String()))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	abbr, err := newAbbreviator(repo)
	if err != nil {
		return nil, err
	}
	var out strings.Builder
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	for i := len(lines) - 1; i >= 0 && (limit < 0 || len(lines)-1-i < limit); i-- {
		prefix, msg, _ := strings.Cut(lines[i], "\t")
		fields := strings.Fields(prefix)
		if len(fields) < 2 {
			continue
		}
		h := plumbing.NewHash(fields[1])
		switch format {
		case "%gs":
			fmt.Fprintln(&out, msg)
		case "%H":
			fmt.Fprintln(&out, h)
		case "%s":
			c, e := repo.CommitObject(h)
			if e != nil {
				return nil, e
			}
			subject, _, _ := strings.Cut(c.Message, "\n")
			fmt.Fprintln(&out, subject)
		default:
			if full {
				c, e := repo.CommitObject(h)
				if e != nil {
					return nil, e
				}
				if len(fields) < 5 {
					return nil, fmt.Errorf("invalid reflog identity")
				}
				who := strings.Join(fields[2:len(fields)-2], " ")
				if out.Len() > 0 {
					out.WriteByte('\n')
				}
				fmt.Fprintf(&out, "commit %s\nReflog: %s@{%d} (%s)\nReflog message: %s\n", h, name, len(lines)-1-i, who, msg)
				_, body, _ := strings.Cut(mediumHeader(c), "\n")
				out.WriteString(body)
				continue
			}
			fmt.Fprintf(&out, "%s %s@{%d}: %s\n", abbr.abbrev(h, 0), name, len(lines)-1-i, msg)
		}
	}
	return &ExecResult{Stdout: out.String()}, nil
}

// Remember the resolved destination as well as its object ID, including unborn HEAD.
func rememberCommandTip(repo *gogit.Repository) error {
	storage, ok := repoFilesystemStorage(repo.Storer)
	if !ok {
		return ErrUnsupported
	}
	dest, ref, err := refDestination(repo, plumbing.HEAD, "")
	if err != nil {
		return err
	}
	var hash plumbing.Hash
	if ref != nil {
		hash = ref.Hash()
	}
	storage.ExpectedTip = plumbing.NewHashReference(dest, hash)
	return nil
}

func appendLogEntry(repo *gogit.Repository, base string, name plumbing.ReferenceName, old, new plumbing.Hash, message string) error {
	write, release, err := lockRefLog(context.Background(), repo, base, name, old, new, message)
	if err != nil {
		return err
	}
	defer release()
	return write()
}

func reserveCommandTip(repo *gogit.Repository) (func(), error) {
	st, ok := repoFilesystemStorage(repo.Storer)
	if !ok || st.ExpectedTip == nil {
		return nil, ErrUnsupported
	}
	return st.LockReference(st.ExpectedTip.Name(), st.ExpectedTip.Hash())
}
