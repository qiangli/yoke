package feed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/feed/gitstore"
)

// PutGitStoreFile publishes an immutable file through the Git sink. Each send
// has its own clone, so an unsuccessful write cannot get into a later push.
// It shares the fetch lock and the host's delay with the readers.
func PutGitStoreFile(ctx context.Context, remote, path string, data []byte) error {
	return syncSend(ctx, remote, func(ctx context.Context) (bool, bool, error) {
		s := gitSink{remote: remote, store: true}
		err := putGitStoreFile(ctx, &s, path, data)
		return s.asked, s.answered, err
	})
}

func putGitStoreFile(ctx context.Context, s *gitSink, path string, data []byte) error {
	remote := s.remote
	base, err := gitStoreDir(remote)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(base, "send-")
	if err != nil {
		return fmt.Errorf("git-store-cache: %w; create the cache with mkdir -p -- %s", err, shellQuote(base))
	}
	s.dir = dir
	_, err = s.Put(ctx, path, data)
	if err == nil {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("git-store-cleanup: file pushed; remove the send clone with rm -rf -- %s: %w", shellQuote(dir), err)
		}
		return nil
	}
	// Keep a committed, unpublished file available for an explicit retry.
	// Nothing in the inbox pass or in a subsequent send pushes this clone.
	local, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if committed, readErr := runGit(local, dir, "show", "HEAD:"+path); readErr == nil && bytes.Equal(committed, data) {
		if _, _, github := gitstore.GitHubRepository(remote); github {
			return fmt.Errorf("git-store-push: unpublished commit kept in %s: %w; use %s before retrying",
				shellQuote(dir), err, gitstore.VerifyCommand(remote))
		}
		clone := "git -C " + shellQuote(dir)
		ref := shellQuote("refs/remotes/origin/" + s.branch)
		return fmt.Errorf("git-store-push: %w; restore write access if needed and retry this commit with %s fetch origin && (! %s show-ref --verify --quiet %s || %s rebase %s) && %s push origin %s",
			err, clone, clone, ref, clone, ref, clone, shellQuote(s.branch))
	}
	if cleanupErr := os.RemoveAll(dir); cleanupErr != nil {
		err = errors.Join(err, fmt.Errorf("git-store-cleanup: remove the send clone with rm -rf -- %s: %w", shellQuote(dir), cleanupErr))
	}
	return gitStoreAccessError("git-store-write", remote, err)
}

// checkStorePath refuses symlinks and conflicting contents in the checkout
// before opening a message path for write.
func (s *gitSink) checkStorePath(path string, data []byte) error {
	parts := strings.Split(path, "/")
	full := s.dir
	for i, part := range parts {
		full = filepath.Join(full, part)
		info, err := os.Lstat(full)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if i < len(parts)-1 && info.IsDir() {
			continue
		}
		if i == len(parts)-1 && info.Mode().IsRegular() {
			existing, err := os.ReadFile(full)
			if err != nil {
				return err
			}
			if bytes.Equal(existing, data) {
				return nil
			}
		}
		return fmt.Errorf("store path %q is already occupied", path)
	}
	return nil
}

// VisitNewGitStoreFiles fetches the store once and visits new blobs under
// prefix. The local cursor tracks the last successfully handled blob at each
// path. Files that fail intake stay pending, and the rest of the pass continues.
func VisitNewGitStoreFiles(ctx context.Context, remote, prefix string, maxBytes int, visit func(path string, data []byte) error) error {
	return visitNewGitStoreFiles(ctx, remote, prefix, maxBytes, 0, visit)
}

func visitNewGitStoreFiles(ctx context.Context, remote, prefix string, maxBytes int, freshFor time.Duration, visit func(path string, data []byte) error) error {
	base, err := gitStoreDir(remote)
	if err != nil {
		return err
	}
	s := gitSink{remote: remote, dir: filepath.Join(base, "inbox"), store: true}
	// The fetch runs outside the store's lock: a reader of the saved copy does
	// not wait for it.
	var stale error
	if !storeRefreshedWithin(base, freshFor) || !s.useLocalClone(ctx) {
		err := syncStore(ctx, remote, base, func(ctx context.Context) error { return s.fetch(ctx, false) })
		var notSynced *NotSyncedError
		if err != nil && !errors.As(err, &notSynced) {
			return err
		}
		stale = err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(base, "inbox.lock"), 5*time.Second, lockfile.Holder{Intent: "read shared Git store"})
	if err != nil {
		return fmt.Errorf("git-store-lock: %w; retry with bashy inbox", err)
	}
	defer lock.Release()
	if !s.useLocalClone(ctx) {
		// Nothing saved yet, and another process may be fetching it now.
		if stale == nil {
			stale = &NotSyncedError{Remote: remote}
		}
		return stale
	}
	ref := "refs/remotes/origin/" + s.branch
	if !gitRemoteRefExists(ctx, s.dir, ref) {
		return stale // empty repository
	}
	tree, err := runGit(ctx, s.dir, "ls-tree", "-rlz", ref, "--", prefix)
	if err != nil {
		return gitStoreAccessError("git-store-list", remote, err)
	}
	cursor := filepath.Join(base, "seen.json")
	seen := map[string]string{}
	if data, err := os.ReadFile(cursor); err == nil {
		if err := json.Unmarshal(data, &seen); err != nil || seen == nil {
			return fmt.Errorf("git-store-cursor: invalid cursor; rebuild it with mv -- %s %s && bashy inbox",
				shellQuote(cursor), shellQuote(cursor+".invalid"))
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("git-store-cursor: %w; restore access with chmod u+rw -- %s && bashy inbox", err, shellQuote(cursor))
	}

	var failures []error
	changed := false
	for _, entry := range bytes.Split(bytes.TrimSuffix(tree, []byte{0}), []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, path, _ := strings.Cut(string(entry), "\t")
		fields := strings.Fields(meta)
		if len(fields) != 4 {
			failures = append(failures, gitStoreAccessError("git-store-list", remote, fmt.Errorf("invalid tree entry %q", entry)))
			continue
		}
		oid := fields[2]
		if seen[path] == oid {
			continue
		}
		var data []byte
		if fields[0] == "100644" || fields[0] == "100755" {
			size, _ := strconv.Atoi(fields[3])
			if size <= maxBytes {
				data, err = runGit(ctx, s.dir, "cat-file", "blob", oid)
				if err != nil {
					failures = append(failures, gitStoreAccessError("git-store-read", remote, err))
					continue
				}
			}
		}
		// A nil blob lets the caller refuse oversized or non-regular files.
		if err := visit(path, data); err != nil {
			if err != ErrStoreFilePending {
				failures = append(failures, err)
			}
			continue
		}
		seen[path] = oid
		changed = true
	}
	if changed {
		if err := saveGitStoreCursor(cursor, seen); err != nil {
			failures = append(failures, fmt.Errorf("git-store-cursor: %w; restore access with chmod u+rwx -- %s && bashy inbox", err, shellQuote(base)))
		}
	}
	if len(failures) == 0 {
		return stale
	}
	return errors.Join(append(failures, stale)...)
}

func saveGitStoreCursor(path string, seen map[string]string) error {
	data, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func gitStoreDir(remote string) (string, error) {
	base, err := sinkBaseDir()
	if err != nil {
		return "", fmt.Errorf("git-store-cache: %w; run export BASHY_HOME=\"$HOME/.bashy\"", err)
	}
	dir := filepath.Join(base, fmt.Sprintf("meet-store-%x", sha256.Sum256([]byte(remote))))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("git-store-cache: %w; restore access with chmod u+rwx -- %s", err, shellQuote(base))
	}
	return dir, nil
}

func gitStoreAccessError(code, remote string, err error) error {
	return fmt.Errorf("[hub-storage-unreachable] %s: %w; use %s", code, err, gitstore.VerifyCommand(remote))
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
