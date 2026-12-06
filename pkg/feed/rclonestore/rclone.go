// Package rclonestore provides the rclone operations shared by room storage
// and circle profile verification.
package rclonestore

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/external/rclone"
)

// Prefix identifies rclone room-store addresses.
const Prefix = "rclone:"

var rcloneRemoteName = regexp.MustCompile(`^[\pL\pN_.+@][\pL\pN_.+@ -]*$`)

// AddressError describes the expected address format and how to find a remote.
func AddressError() error {
	return fmt.Errorf("rclone store: expected rclone:REMOTE:FOLDER; choose a configured remote with bashy rclone listremotes")
}

// ValidAddress accepts a configured remote and a circle folder.
// The on-the-fly local backend is available to the storage seam for local tests.
func ValidAddress(address string) bool {
	_, _, ok := ParseAddress(address, false)
	return ok
}

// ParseAddress separates the rclone target and remote root.
func ParseAddress(address string, allowLocal bool) (target, remote string, ok bool) {
	raw, tagged := strings.CutPrefix(address, Prefix)
	if !tagged || strings.ContainsAny(raw, "#\t\r\n\x00") {
		return "", "", false
	}
	if dir, local := strings.CutPrefix(raw, ":local:"); local {
		return raw, ":local:", allowLocal && filepath.IsAbs(dir)
	}
	name, folder, found := strings.Cut(raw, ":")
	folder = strings.TrimRight(folder, "/")
	if !found || !rcloneRemoteName.MatchString(name) || strings.HasSuffix(name, " ") ||
		folder == "" || folder == "." || strings.HasPrefix(folder, "/") || strings.ContainsAny(folder, "\\:") ||
		path.Clean(folder) != folder || folder == ".." || strings.HasPrefix(folder, "../") {
		return "", "", false
	}
	return name + ":" + folder, name + ":", true
}

// Run invokes the managed rclone binary and captures its output.
func Run(ctx context.Context, args ...string) ([]byte, error) {
	bin, err := rclone.Path(ctx, "")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		out := strings.TrimSpace(stderr.String() + "\n" + stdout.String())
		if out == "" {
			out = err.Error()
		}
		return nil, fmt.Errorf("feed: rclone %s: %s", strings.Join(args, " "), out)
	}
	return stdout.Bytes(), nil
}

// Upload stages data in a temporary file and copies it to dest.
func Upload(ctx context.Context, run func(context.Context, ...string) ([]byte, error), name, dest string, data []byte) error {
	tmp, err := os.CreateTemp("", "feed-rclone-put-*")
	if err != nil {
		return fmt.Errorf("feed: rclone sink %q: temp file: %w", name, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("feed: rclone sink %q: temp file: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("feed: rclone sink %q: temp file: %w", name, err)
	}
	if _, err := run(ctx, "copyto", tmpName, dest); err != nil {
		return err
	}
	return nil
}

// Probe checks write, read and delete access in the circle folder.
func Probe(ctx context.Context, address string) error {
	return probeWithRunner(ctx, address, Run)
}

func probeWithRunner(ctx context.Context, address string, run func(context.Context, ...string) ([]byte, error)) error {
	target, remote, ok := ParseAddress(address, false)
	if !ok {
		return AddressError()
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	probe := fmt.Sprintf("%s/bashy-store-probe-%x", target, nonce)
	want := []byte("bashy circle storage probe\n")
	if err := Upload(ctx, run, "room store", probe, want); err != nil {
		return AccessError("write probe", remote, err)
	}

	got, err := run(ctx, "cat", probe, "--count", strconv.Itoa(len(want)+1))
	switch {
	case err != nil:
		err = AccessError("read probe", remote, err)
	case !bytes.Equal(got, want):
		err = AccessError("read probe", remote, errors.New("probe contents differ from the uploaded bytes"))
	}

	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, deleteErr := run(cleanup, "deletefile", probe); deleteErr != nil {
		deleteErr = fmt.Errorf("%w; retry cleanup with bashy rclone deletefile %s", deleteErr, shellQuote(probe))
		err = errors.Join(err, AccessError("delete probe", remote, deleteErr))
	}
	return err
}

// AccessError reports the failed rclone operation and a command for repairing access.
func AccessError(step, remote string, err error) error {
	name := strings.TrimSuffix(remote, ":")
	if strings.ContainsRune(name, ' ') {
		name, remote = shellQuote(name), shellQuote(remote)
	}
	fix := "run bashy rclone config to check the remote settings and bashy rclone lsd " + remote + " to check access"
	if strings.Contains(err.Error(), "didn't find section in config file") {
		fix = "remote is not configured; use bashy rclone config create " + name + " drive for Google Drive or bashy rclone config create " + name + " s3 for S3-compatible storage, then run bashy rclone lsd " + remote
	}
	return fmt.Errorf("[hub-storage-unreachable] rclone store %s: %w; %s", step, err, fix)
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
