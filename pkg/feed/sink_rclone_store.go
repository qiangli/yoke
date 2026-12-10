package feed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
	"github.com/qiangli/yoke/pkg/feed/rclonestore"
)

var runRoomRclone = runRclone

// ErrStoreFilePending leaves a visited file eligible for retry without failing intake.
var ErrStoreFilePending = errors.New("store file pending")

// PutStoreFile publishes a file to a Git or rclone room store.
func PutStoreFile(ctx context.Context, address, file string, data []byte) error {
	if !strings.HasPrefix(address, rclonestore.Prefix) {
		return PutGitStoreFile(ctx, address, file, data)
	}
	s, remote, err := openRcloneRoomStore(address)
	if err != nil {
		return err
	}
	return putRcloneStoreFile(ctx, s, remote, file, data)
}

// VisitNewStoreFiles visits pending files under prefix in a Git or rclone room store.
func VisitNewStoreFiles(ctx context.Context, address, prefix string, maxBytes int, visit func(path string, data []byte) error) error {
	return VisitStoreFilesWithin(ctx, address, prefix, maxBytes, 0, visit)
}

// VisitStoreFilesWithin is VisitNewStoreFiles that skips the network refresh
// when this host refreshed the store within freshFor: a Git store lists its
// local clone instead of fetching, and an rclone store reuses its last
// listing. Files not yet visited, held or failed ones included, are still
// visited on every call, so their reports repeat; only files that reached
// the store since the refresh wait for the next one. freshFor <= 0 always
// refreshes. Only a successful refresh is recorded, so an unreachable store
// is tried, and reported, on every call.
func VisitStoreFilesWithin(ctx context.Context, address, prefix string, maxBytes int, freshFor time.Duration, visit func(path string, data []byte) error) error {
	if !strings.HasPrefix(address, rclonestore.Prefix) {
		return visitNewGitStoreFiles(ctx, address, prefix, maxBytes, freshFor, visit)
	}
	s, remote, err := openRcloneRoomStore(address)
	if err != nil {
		return err
	}
	return visitNewRcloneStoreFiles(ctx, s, remote, prefix, maxBytes, freshFor, visit)
}

// storeRefreshedWithin reports whether the store cached under base was
// refreshed from its remote within freshFor.
func storeRefreshedWithin(base string, freshFor time.Duration) bool {
	if freshFor <= 0 {
		return false
	}
	fi, err := os.Stat(filepath.Join(base, "refreshed"))
	return err == nil && time.Since(fi.ModTime()) < freshFor
}

// markStoreRefreshed records a successful refresh. It is best effort: a
// stamp that cannot be written only means the next call refreshes again.
func markStoreRefreshed(base string) {
	stamp := filepath.Join(base, "refreshed")
	if os.WriteFile(stamp, nil, 0o600) == nil {
		now := time.Now()
		_ = os.Chtimes(stamp, now, now)
	}
}

func openRcloneRoomStore(address string) (*rcloneSink, string, error) {
	target, remote, ok := rclonestore.ParseAddress(address, true)
	if !ok {
		return nil, "", rclonestore.AddressError()
	}
	return &rcloneSink{name: "room store", target: target, run: runRoomRclone}, remote, nil
}

func putRcloneStoreFile(ctx context.Context, s *rcloneSink, remote, file string, data []byte) error {
	rel, err := validateRelPath(file)
	if err != nil {
		return fmt.Errorf("rclone store write: %w; inspect the message path with bashy meet show ROOM", err)
	}
	if err := rclonestore.Upload(ctx, s.run, s.name, s.dest(rel), data); err != nil {
		return rclonestore.AccessError("write", remote, err)
	}
	return nil
}

type rcloneStoreEntry struct {
	Path    string
	Size    int64
	ModTime string
	Hashes  map[string]string
}

func (e rcloneStoreEntry) version() string {
	for name, hash := range e.Hashes {
		if hash == "" {
			delete(e.Hashes, name)
		}
	}
	if len(e.Hashes) > 0 {
		hashes, _ := json.Marshal(e.Hashes)
		return fmt.Sprintf("%d:%s", e.Size, hashes)
	}
	return fmt.Sprintf("%d:%s", e.Size, e.ModTime)
}

func visitNewRcloneStoreFiles(ctx context.Context, s *rcloneSink, remote, prefix string, maxBytes int, freshFor time.Duration, visit func(path string, data []byte) error) error {
	base, err := gitStoreDir(rclonestore.Prefix + s.target)
	if err != nil {
		return err
	}
	lock, err := lockfile.AcquireWithin(filepath.Join(base, "inbox.lock"), 5*time.Second, lockfile.Holder{Intent: "pull shared rclone store"})
	if err != nil {
		return fmt.Errorf("rclone-store-lock: %w; retry with bashy inbox", err)
	}
	defer lock.Release()

	dir := s.target
	if prefix != "" {
		prefix, err = validateRelPath(prefix)
		if err != nil {
			return fmt.Errorf("rclone store list: %w; retry with bashy inbox", err)
		}
		dir = s.dest(prefix)
	}
	listCache := filepath.Join(base, "list.json")
	var list []byte
	if storeRefreshedWithin(base, freshFor) {
		list, _ = os.ReadFile(listCache)
	}
	if list == nil {
		list, err = s.run(ctx, "lsjson", dir, "-R", "--files-only", "--hash")
		if err != nil {
			if strings.Contains(err.Error(), "directory not found") {
				return nil // An unused or emptied circle may have no rooms directory.
			}
			return rclonestore.AccessError("list", remote, err)
		}
		if os.WriteFile(listCache, list, 0o600) == nil {
			markStoreRefreshed(base)
		}
	}
	var entries []rcloneStoreEntry
	if err := json.Unmarshal(list, &entries); err != nil {
		return rclonestore.AccessError("list", remote, err)
	}

	cursor := filepath.Join(base, "seen.json")
	seen := map[string]string{}
	if data, err := os.ReadFile(cursor); err == nil {
		if err := json.Unmarshal(data, &seen); err != nil || seen == nil {
			return fmt.Errorf("rclone-store-cursor: invalid cursor; rebuild it with mv -- %s %s && bashy inbox",
				shellQuote(cursor), shellQuote(cursor+".invalid"))
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("rclone-store-cursor: %w; restore access with chmod u+rw -- %s && bashy inbox", err, shellQuote(cursor))
	}

	var failures []error
	changed := false
	for _, entry := range entries {
		rel, err := validateRelPath(entry.Path)
		if err != nil || rel != entry.Path {
			failures = append(failures, rclonestore.AccessError("list", remote, fmt.Errorf("invalid relative entry %q", entry.Path)))
			continue
		}
		file := path.Join(prefix, rel)
		version := entry.version()
		if seen[file] == version {
			continue
		}
		var data []byte
		if entry.Size >= 0 && entry.Size <= int64(maxBytes) {
			// Bound the download even if the object grew after the listing.
			data, err = s.run(ctx, "cat", s.dest(file), "--count", strconv.FormatUint(uint64(maxBytes)+1, 10))
			if err != nil {
				failures = append(failures, rclonestore.AccessError("read", remote, err))
				continue
			}
			if len(data) > maxBytes {
				data = nil
			}
		}
		// As in Git intake, nil lets the visitor refuse an oversized object.
		if err := visit(file, data); err != nil {
			if err != ErrStoreFilePending {
				failures = append(failures, err)
			}
			continue
		}
		seen[file], changed = version, true
	}
	if changed {
		if err := saveGitStoreCursor(cursor, seen); err != nil {
			failures = append(failures, fmt.Errorf("rclone-store-cursor: %w; restore access with chmod u+rwx -- %s && bashy inbox", err, shellQuote(base)))
		}
	}
	return errors.Join(failures...)
}
