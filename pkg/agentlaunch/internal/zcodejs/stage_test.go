package zcodejs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func tgz(t *testing.T, name string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	w := tar.NewWriter(gz)
	for _, p := range []string{name, "package/bin/tsc"} {
		data := []byte("line one\nold\n")
		if err := w.WriteHeader(&tar.Header{Name: p, Mode: 0755, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestInstallOffline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ZCode supports Unix hosts only")
	}
	t.Setenv("BASHY_OFFLINE", "1")
	cache := t.TempDir()
	data := tgz(t, "package/index.js")
	sum := sha512.Sum512(data)
	digest := fmt.Sprintf("%x", sum)
	tarball := filepath.Join(cache, digest+".tgz")
	write := func(file string, b []byte) {
		t.Helper()
		if err := os.WriteFile(file, b, 0644); err != nil {
			t.Fatal(err)
		}
	}
	patch := []byte("diff --git a/index.js b/index.js\n--- a/index.js\n+++ b/index.js\n@@ -2 +2 @@\n-old\n+new\n")
	setup := func() string {
		root := t.TempDir()
		for _, dir := range []string{"patches", "apps/zcode-cli/packages/cli", "packages/shared", "packages/zcode-cua"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
				t.Fatal(err)
			}
		}
		write(filepath.Join(root, "patches/fixture.patch"), patch)
		var lock strings.Builder
		fmt.Fprintf(&lock, `lockfileVersion: '9.0'
patchedDependencies:
  fixture@1.0.0:
    path: patches/fixture.patch
    hash: %s
importers:
  .:
    dependencies:
      '@zcode/shared': {version: 'link:packages/shared'}
      '@zcode/zcode-cua': {version: 'link:packages/zcode-cua'}
      '@types/node': {version: '1.0.0'}
      typescript: {version: '1.0.0'}
      tsx: {version: '1.0.0'}
      zod: {version: '1.0.0'}
      dotenv: {version: '1.0.0'}
  apps/zcode-cli:
    devDependencies:
      '@types/node': {version: '1.0.0'}
      typescript: {version: '1.0.0'}
      tsx: {version: '1.0.0'}
      esbuild: {version: '1.0.0'}
      dotenv: {version: '1.0.0'}
      proxy-agent: {version: '1.0.0'}
  apps/zcode-cli/packages/cli:
    dependencies:
      '@zcode/shared': {version: 'link:../../../../packages/shared'}
      fixture: {version: '1.0.0(patch_hash=%s)'}
  packages/shared: {}
  packages/zcode-cua: {}
packages:
`, id(string(patch)), id(string(patch)))
		names := strings.Fields("@types/node typescript tsx zod dotenv esbuild proxy-agent")
		for _, n := range append(names, "fixture") {
			fmt.Fprintf(&lock, "  '%s@1.0.0': {resolution: {integrity: sha512-%s}}\n", n, base64.StdEncoding.EncodeToString(sum[:]))
		}
		lock.WriteString("snapshots:\n")
		for _, n := range names {
			fmt.Fprintf(&lock, "  '%s@1.0.0': {}\n", n)
		}
		fmt.Fprintf(&lock, "  'fixture@1.0.0(patch_hash=%s)': {dependencies: {tsx: '1.0.0'}}\n", id(string(patch)))
		write(filepath.Join(root, "pnpm-lock.yaml"), []byte(lock.String()))
		return root
	}
	ctx := context.Background()
	root := setup()
	if err := Install(ctx, root, cache); err == nil {
		t.Fatal("accepted missing package")
	}
	write(tarball, []byte("corrupt"))
	if err := Install(ctx, root, cache); err == nil || !strings.Contains(err.Error(), "integrity") {
		t.Fatal(err)
	}
	write(tarball, data)
	if err := Install(ctx, root, cache); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "apps/zcode-cli/packages/cli/node_modules")
	b, err := os.ReadFile(filepath.Join(cli, "fixture/index.js"))
	if err != nil || string(b) != "line one\nnew\n" {
		t.Fatal(err, string(b))
	}
	for _, p := range []string{filepath.Join(cli, "@zcode/shared"), filepath.Join(root, "node_modules/.bin/tsc")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := Install(ctx, root, cache); err == nil {
		t.Fatal("overwrote staged tree")
	}
	changed := setup()
	write(filepath.Join(changed, "patches/fixture.patch"), []byte("invalid"))
	if err := Install(ctx, changed, cache); err == nil || !strings.Contains(err.Error(), "patch digest") {
		t.Fatal(err)
	}
	if err := applyPatch(filepath.Join(cli, "fixture"), patch); err == nil {
		t.Fatal("accepted mismatched patch context")
	}
}

func TestRejectUnsafeArchive(t *testing.T) {
	if err := extract(tgz(t, "package/../escape"), t.TempDir()); err == nil {
		t.Fatal("accepted traversal")
	}
}
