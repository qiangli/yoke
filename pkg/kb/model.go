package kb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Pinned local embedding model specification for kb semantic/hybrid search.
// Downloaded once by `bashy kb prepare`, verified by SHA-256 before use,
// never fetched by `kb search`.
const (
	EmbedModelName     = "BAAI/bge-small-en-v1.5"
	EmbedModelSlug     = "bge-small-en-v1.5"
	EmbedModelLicense  = "MIT"
	EmbedModelRevision = "5c38ec7c405ec4b44b94cc5a9bb96e735b38267a"
	EmbedModelDim      = 384
	EmbedModelBaseURL  = "https://huggingface.co/BAAI/bge-small-en-v1.5/resolve/" + EmbedModelRevision
)

type modelFileSpec struct {
	Name   string
	Size   int64
	SHA256 string
}

var pinnedModelFiles = []modelFileSpec{
	{
		Name:   "config.json",
		Size:   743,
		SHA256: "094f8e891b932f2000c92cfc663bac4c62069f5d8af5b5278c4306aef3084750",
	},
	{
		Name:   "vocab.txt",
		Size:   231508,
		SHA256: "07eced375cec144d27c900241f3e339478dec958f92fddbc551f295c992038a3",
	},
	{
		Name:   "model.safetensors",
		Size:   133466304,
		SHA256: "3c9f31665447c8911517620762200d2245a2518d6e7208acc78cd9db317e21ad",
	},
}

// EmbedModelTotalBytes is the exact combined byte size of the pinned model files.
func EmbedModelTotalBytes() int64 {
	var total int64
	for _, f := range pinnedModelFiles {
		total += f.Size
	}
	return total
}

// ModelDir returns the directory under BASHY_HOME where the pinned kb model lives.
func ModelDir(bashyHome string) string {
	return filepath.Join(bashyHome, "models", EmbedModelSlug)
}

// VerifyModelFiles verifies that every pinned model file exists in dir and matches
// its exact pinned SHA-256 digest. Never touches the network.
func VerifyModelFiles(dir string) error {
	for _, spec := range pinnedModelFiles {
		p := filepath.Join(dir, spec.Name)
		got, err := fileSHA256(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("kb model missing (%s)", spec.Name)
			}
			return fmt.Errorf("kb model unreadable (%s): %w", spec.Name, err)
		}
		if !strings.EqualFold(got, spec.SHA256) {
			return fmt.Errorf("kb model broken (%s SHA-256 mismatch)", spec.Name)
		}
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isAllowedModelURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" {
		h := u.Hostname()
		return h == "127.0.0.1" || h == "::1"
	}
	return false
}

// DownloadModelFiles fetches any missing or invalid pinned model files from baseURL
// (default EmbedModelBaseURL) into dir, writing atomically via temp file + rename
// and verifying each file's SHA-256 before moving it into place.
func DownloadModelFiles(ctx context.Context, dir, baseURL string, client *http.Client) (downloaded int, err error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = EmbedModelBaseURL
	}
	baseURL = strings.TrimRight(baseURL, "/")
	parsedBase, err := url.Parse(baseURL)
	if err != nil || !isAllowedModelURL(parsedBase) {
		return 0, fmt.Errorf("kb prepare: download URL must use https")
	}
	if client == nil {
		client = &http.Client{
			Timeout: 10 * time.Minute,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if !isAllowedModelURL(req.URL) {
					return fmt.Errorf("kb prepare: redirect URL must use https (%s)", req.URL.Scheme)
				}
				return nil
			},
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, fmt.Errorf("kb prepare: create model dir: %w", err)
	}
	for _, spec := range pinnedModelFiles {
		dst := filepath.Join(dir, spec.Name)
		if got, err := fileSHA256(dst); err == nil && strings.EqualFold(got, spec.SHA256) {
			continue
		}
		url := baseURL + "/" + spec.Name
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return downloaded, fmt.Errorf("kb prepare: request %s: %w", spec.Name, err)
		}
		resp, err := client.Do(req)
		if err != nil {
			return downloaded, fmt.Errorf("kb prepare: download %s: %w", spec.Name, err)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return downloaded, fmt.Errorf("kb prepare: download %s: HTTP %s", spec.Name, resp.Status)
		}
		tmp, err := os.CreateTemp(dir, "."+spec.Name+".tmp-*")
		if err != nil {
			resp.Body.Close()
			return downloaded, err
		}
		tmpName := tmp.Name()
		h := sha256.New()
		limit := spec.Size + (1 << 20) // bounded upper cap above exact pinned size
		n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, limit))
		resp.Body.Close()
		closeErr := tmp.Close()
		if copyErr != nil {
			_ = os.Remove(tmpName)
			return downloaded, fmt.Errorf("kb prepare: write %s: %w", spec.Name, copyErr)
		}
		if closeErr != nil {
			_ = os.Remove(tmpName)
			return downloaded, closeErr
		}
		got := hex.EncodeToString(h.Sum(nil))
		if n != spec.Size || !strings.EqualFold(got, spec.SHA256) {
			_ = os.Remove(tmpName)
			return downloaded, fmt.Errorf("kb prepare: %s failed integrity check (size=%d want %d, sha256=%s want %s)",
				spec.Name, n, spec.Size, got, spec.SHA256)
		}
		if err := os.Chmod(tmpName, 0o600); err != nil {
			_ = os.Remove(tmpName)
			return downloaded, err
		}
		if err := os.Rename(tmpName, dst); err != nil {
			_ = os.Remove(tmpName)
			return downloaded, err
		}
		downloaded++
	}
	return downloaded, nil
}

// cachedEncoder caches the verified in-process encoder per model directory within
// a single process (so repeated MCP calls do not reload weights).
var encoderCache struct {
	mu  sync.Mutex
	dir string
	enc *bertEncoder
}

func loadVerifiedEncoder(dir string) (*bertEncoder, error) {
	if err := VerifyModelFiles(dir); err != nil {
		return nil, err
	}
	encoderCache.mu.Lock()
	defer encoderCache.mu.Unlock()
	if encoderCache.enc != nil && encoderCache.dir == dir {
		return encoderCache.enc, nil
	}
	enc, err := loadBERTEncoder(
		filepath.Join(dir, "config.json"),
		filepath.Join(dir, "vocab.txt"),
		filepath.Join(dir, "model.safetensors"),
	)
	if err != nil {
		return nil, err
	}
	encoderCache.dir = dir
	encoderCache.enc = enc
	return enc, nil
}
