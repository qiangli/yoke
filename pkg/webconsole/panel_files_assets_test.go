// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gtsteffaniak/filebrowser/backend/fbembed"
	"github.com/qiangli/yoke/pkg/binmgr"
)

func makeTestDistZip(t *testing.T) ([]byte, string, int64) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f, err := zw.Create("public/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("<!doctype html><html><body>ok</body></html>")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), int64(len(data))
}

func withTestFilesAssets(t *testing.T, url, sha string, size int64) {
	t.Helper()
	oldURL, oldSHA, oldSize := fbDistURLVar, fbDistSHA256Var, fbDistSizeVar
	fbDistURLVar, fbDistSHA256Var, fbDistSizeVar = url, sha, size
	t.Cleanup(func() {
		fbDistURLVar, fbDistSHA256Var, fbDistSizeVar = oldURL, oldSHA, oldSize
	})
}

func TestLoadFilesAssetsFetchCacheAndOffline(t *testing.T) {
	data, sha, size := makeTestDistZip(t)
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cache := t.TempDir()
	t.Setenv("BASHY_BIN_CACHE", cache)
	t.Setenv("BASHY_OFFLINE", "")
	withTestFilesAssets(t, srv.URL+"/dist.zip", sha, size)

	fsys, err := loadFilesAssets(context.Background())
	if err != nil {
		t.Fatalf("first loadFilesAssets: %v", err)
	}
	got, err := fs.ReadFile(fsys, "public/index.html")
	if err != nil || !strings.Contains(string(got), "ok") {
		t.Fatalf("read public/index.html: %q, %v", got, err)
	}
	if hits != 1 {
		t.Fatalf("hits = %d, want 1", hits)
	}

	// Second load must hit cache with no network.
	srv.Close()
	t.Setenv("BASHY_OFFLINE", "1")
	if _, err := loadFilesAssets(context.Background()); err != nil {
		t.Fatalf("cached offline loadFilesAssets: %v", err)
	}

	// ExportSeed / ImportSeed must carry the cached dist.zip into a fresh cache.
	seed := filepath.Join(t.TempDir(), "seed.tar")
	if err := binmgr.ExportSeed(context.Background(), seed); err != nil {
		t.Fatalf("ExportSeed: %v", err)
	}
	fresh := t.TempDir()
	t.Setenv("BASHY_BIN_CACHE", fresh)
	if err := binmgr.ImportSeed(context.Background(), seed); err != nil {
		t.Fatalf("ImportSeed: %v", err)
	}
	if _, err := loadFilesAssets(context.Background()); err != nil {
		t.Fatalf("imported offline loadFilesAssets: %v", err)
	}
}

func TestLoadFilesAssetsRefusesBadDigestOrSize(t *testing.T) {
	data, sha, size := makeTestDistZip(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	defer srv.Close()

	cache := t.TempDir()
	t.Setenv("BASHY_BIN_CACHE", cache)
	t.Setenv("BASHY_OFFLINE", "")

	// Wrong SHA-256.
	withTestFilesAssets(t, srv.URL+"/dist.zip", strings.Repeat("0", 64), size)
	if _, err := loadFilesAssets(context.Background()); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") || !strings.Contains(err.Error(), "bashy self seed export") {
		t.Fatalf("expected sha256 mismatch with fix hint, got %v", err)
	}
	// Wrong size.
	withTestFilesAssets(t, srv.URL+"/dist.zip", sha, size+1)
	if _, err := loadFilesAssets(context.Background()); err == nil || !strings.Contains(err.Error(), "size mismatch") || !strings.Contains(err.Error(), "bashy self seed export") {
		t.Fatalf("expected size mismatch with fix hint, got %v", err)
	}
	// HTTP error.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	}))
	defer errSrv.Close()
	withTestFilesAssets(t, errSrv.URL+"/dist.zip", sha, size)
	if _, err := loadFilesAssets(context.Background()); err == nil || !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "bashy self seed export") {
		t.Fatalf("expected HTTP 502 error with fix hint, got %v", err)
	}
	if entries, _ := os.ReadDir(cache); len(entries) != 0 {
		t.Fatalf("expected empty cache after failed verification, got %v", entries)
	}
}

func TestLoadFilesAssetsOfflineMessage(t *testing.T) {
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	t.Setenv("BASHY_OFFLINE", "1")
	_, err := loadFilesAssets(context.Background())
	if err == nil {
		t.Fatal("expected offline error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "bashy self seed export") || !strings.Contains(msg, "bashy self import") {
		t.Fatalf("offline error missing actionable command: %q", msg)
	}
}

func TestFilesPanelUsesEmbeddedAssetsWhenPresent(t *testing.T) {
	if !fbembed.EmbeddedAssets {
		t.Skip("fbembed built with -tags fbembed_external_assets; embedded assets omitted")
	}
	t.Setenv("BASHY_BIN_CACHE", t.TempDir())
	t.Setenv("BASHY_OFFLINE", "1")
	h, closer, err := filesPanel(t.TempDir(), false)
	if err != nil {
		t.Fatalf("filesPanel: %v", err)
	}
	defer func() { _ = closer() }()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / with embedded assets offline = %d, want 200 (body=%q)", rec.Code, rec.Body.String())
	}
}
