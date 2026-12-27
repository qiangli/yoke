package git

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// lockRefLog prepares the next log contents without replacing the live log.
// A ref update can therefore detect an obstructed log before moving the ref.
func lockRefLog(ctx context.Context, repo *gogit.Repository, base string, name plumbing.ReferenceName, old, new plumbing.Hash, message string) (commit, cleanup func() error, err error) {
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
		switch strings.ToLower(cfg.Raw.Section("core").Option("logallrefupdates")) {
		case "always":
		case "", "true", "yes", "on", "1":
			if name != plumbing.HEAD && !name.IsBranch() && !name.IsRemote() && name != "refs/notes/commits" {
				return noOp, noOp, nil
			}
		case "false", "no", "off", "0":
			return noOp, noOp, nil
		default:
			return nil, nil, ErrUnsupported
		}
	}
	_, who, err := commitIdentities(ctx, repo)
	if err != nil {
		return nil, nil, err
	}
	var entry strings.Builder
	fmt.Fprintf(&entry, "%s %s ", old, new)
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
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return nil, nil, err
	}
	var published bool
	cleanup = func() error {
		if published {
			return nil
		}
		return os.Remove(lock.Name())
	}
	if current, err := os.Open(path); err == nil {
		_, copyErr := io.Copy(lock, current)
		err = errors.Join(copyErr, current.Close())
		if err != nil {
			_ = lock.Close()
			_ = cleanup()
			return nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		_ = lock.Close()
		_ = cleanup()
		return nil, nil, err
	}
	_, err = lock.WriteString(entry.String())
	if err := errors.Join(err, lock.Close()); err != nil {
		_ = cleanup()
		return nil, nil, err
	}
	commit = func() error {
		if err := os.Rename(lock.Name(), path); err != nil {
			return err
		}
		published = true
		return nil
	}
	return commit, cleanup, nil
}
