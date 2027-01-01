package feed

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/pkg/feed/rclonestore"
)

// ReadStoreFile reads one file under prefix from the copy of a room store that
// the last VisitStoreFilesWithin listed, so the visitor can read a file that
// belongs to the one it was given. It is for use inside that visit, which
// holds the store's lock. A file the store does not have is os.ErrNotExist.
func ReadStoreFile(ctx context.Context, address, prefix, file string, maxBytes int) ([]byte, error) {
	if strings.HasPrefix(address, rclonestore.Prefix) {
		return readRcloneStoreFile(ctx, address, prefix, file, maxBytes)
	}
	base, err := gitStoreDir(address)
	if err != nil {
		return nil, err
	}
	s := gitSink{remote: address, dir: filepath.Join(base, "inbox"), store: true}
	if !s.useLocalClone(ctx) {
		return nil, gitStoreAccessError("git-store-read", address, fmt.Errorf("no local copy"))
	}
	full := path.Join(prefix, file)
	entry, err := runGit(ctx, s.dir, "ls-tree", "-lz", "refs/remotes/origin/"+s.branch, "--", full)
	if err != nil {
		return nil, gitStoreAccessError("git-store-list", address, err)
	}
	if len(entry) == 0 {
		return nil, os.ErrNotExist
	}
	meta, _, _ := bytes.Cut(entry, []byte{'\t'})
	fields := strings.Fields(string(meta))
	if len(fields) != 4 || fields[0] != "100644" && fields[0] != "100755" {
		return nil, gitStoreAccessError("git-store-read", address, fmt.Errorf("%q is not a regular file", full))
	}
	if size, err := strconv.Atoi(fields[3]); err != nil || size > maxBytes {
		return nil, gitStoreAccessError("git-store-read", address, fmt.Errorf("%q is too large", full))
	}
	data, err := runGit(ctx, s.dir, "cat-file", "blob", fields[2])
	if err != nil {
		return nil, gitStoreAccessError("git-store-read", address, err)
	}
	return data, nil
}

func readRcloneStoreFile(ctx context.Context, address, prefix, file string, maxBytes int) ([]byte, error) {
	s, remote, err := openRcloneRoomStore(address)
	if err != nil {
		return nil, err
	}
	base, err := gitStoreDir(rclonestore.Prefix + s.target)
	if err != nil {
		return nil, err
	}
	list, err := os.ReadFile(filepath.Join(base, "list.json"))
	var entries []rcloneStoreEntry
	if err == nil {
		err = json.Unmarshal(list, &entries)
	}
	if err != nil {
		return nil, rclonestore.AccessError("list", remote, err)
	}
	for _, entry := range entries {
		if entry.Path != file {
			continue
		}
		data, err := s.run(ctx, "cat", s.dest(path.Join(prefix, file)), "--count", strconv.Itoa(maxBytes+1))
		if err == nil && len(data) > maxBytes {
			err = fmt.Errorf("%q is too large", file)
		}
		if err != nil {
			return nil, rclonestore.AccessError("read", remote, err)
		}
		return data, nil
	}
	return nil, os.ErrNotExist
}
