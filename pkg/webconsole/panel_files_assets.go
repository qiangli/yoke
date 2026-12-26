// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/qiangli/yoke/pkg/binmgr"
)

const (
	fbDistName    = "fbembed-dist"
	fbDistVersion = "b9692f3f4995"
	fbDistFile    = "dist.zip"
	fbDistURL     = "https://raw.githubusercontent.com/qiangli/filebrowser-quantum/b9692f3f49956c7bf820ec14d581c1617b19a4d8/backend/fbembed/dist.zip"
	fbDistSHA256  = "a6e1f7b36c26311f936898ac51bb924daa81e0ddbd3ffc24aae69e62af9895e7"
	fbDistSize    = int64(7512151)
)

// Test seam variables; production uses the pinned constants above.
var (
	fbDistURLVar    = fbDistURL
	fbDistSHA256Var = fbDistSHA256
	fbDistSizeVar   = fbDistSize
	fbDistTimeout   = 5 * time.Minute
)

const errFilesAssetsHint = "retry when online, or transfer the cache with 'bashy self seed export' and 'bashy self import'"

var errFilesAssetsOffline = errors.New("file browser web assets are not cached offline; open /files/ once while online, or transfer the cache with 'bashy self seed export' and 'bashy self import'")

func filesAssetsCachePath() (string, error) {
	root, err := binmgr.CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, fbDistName, fbDistVersion, fbDistFile), nil
}

func verifyFilesAssetsBytes(data []byte, wantSize int64, wantSHA256 string) error {
	if int64(len(data)) != wantSize {
		return fmt.Errorf("fbembed dist.zip size mismatch: got %d bytes, want %d (%s)", len(data), wantSize, errFilesAssetsHint)
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if got != wantSHA256 {
		return fmt.Errorf("fbembed dist.zip sha256 mismatch: got %s, want %s (%s)", got, wantSHA256, errFilesAssetsHint)
	}
	return nil
}

func openFilesAssetsZip(data []byte) (fs.FS, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("open fbembed dist.zip: %w", err)
	}
	return zr, nil
}

// EnsureFilesAssets ensures the pinned File Browser frontend dist.zip is
// present and verified in the binmgr cache so offline bootstrap archives carry
// it for release builds compiled with -tags fbembed_external_assets.
func EnsureFilesAssets(ctx context.Context) error {
	_, err := loadFilesAssets(ctx)
	return err
}

// loadFilesAssets returns the File Browser frontend fs.FS from the binmgr
// cache, fetching it once from the pinned public filebrowser-quantum commit
// when absent. Storing it at <binmgr.CacheDir()>/fbembed-dist/<commit>/dist.zip
// lets `self bootstrap`, `self seed export`, and `self import` carry it
// automatically with checksum verification.
func loadFilesAssets(ctx context.Context) (fs.FS, error) {
	cachePath, err := filesAssetsCachePath()
	if err != nil {
		return nil, err
	}
	if data, err := os.ReadFile(cachePath); err == nil {
		if vErr := verifyFilesAssetsBytes(data, fbDistSizeVar, fbDistSHA256Var); vErr == nil {
			return openFilesAssetsZip(data)
		}
		// Corrupt or mismatched cache entry: refuse offline, otherwise refetch.
		if binmgr.Offline() {
			return nil, fmt.Errorf("%w (cached copy failed verification)", errFilesAssetsOffline)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read cached fbembed dist.zip: %w", err)
	}

	if binmgr.Offline() {
		return nil, errFilesAssetsOffline
	}

	reqCtx, cancel := context.WithTimeout(ctx, fbDistTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fbDistURLVar, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch fbembed dist.zip: %w (%s)", err, errFilesAssetsHint)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch fbembed dist.zip: HTTP %s (%s)", resp.Status, errFilesAssetsHint)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, fbDistSizeVar+1))
	if err != nil {
		return nil, fmt.Errorf("read fbembed dist.zip: %w (%s)", err, errFilesAssetsHint)
	}
	if err := verifyFilesAssetsBytes(data, fbDistSizeVar, fbDistSHA256Var); err != nil {
		return nil, err
	}
	zr, err := openFilesAssetsZip(data)
	if err != nil {
		return nil, err
	}

	// Atomically store verified zip in binmgr cache.
	dir := filepath.Dir(cachePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create fbembed cache dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".dl-dist-*.zip")
	if err != nil {
		return nil, fmt.Errorf("create temp fbembed dist.zip: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("write temp fbembed dist.zip: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	if err := os.Rename(tmpPath, cachePath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("cache fbembed dist.zip: %w", err)
	}
	return zr, nil
}
