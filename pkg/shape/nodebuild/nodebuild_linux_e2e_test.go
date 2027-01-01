//go:build linux

// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package nodebuild

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// TestNodeBuildHostileViteContainerE2E exercises a real Linux container build
// with isolated podman storage, verifying:
//  1. A tiny made-up Vite-style app builds dist/index.html inside node:22-slim
//     and proves a synthetic host-only environment marker is absent inside the
//     running container build.
//  2. A hostile vite.config trying to read a file outside /work fails.
//  3. A hostile vite.config trying to open a network connection fails.
//  4. A hostile vite.config looping forever hits the timeout and leaves zero
//     running/stopped bashy-nodebuild-* containers behind.
//  5. A hostile vite.config allocating memory past MaxRSSBytes is killed.
//
// Run on the Linux test host with: BASHY_TEST_REAL_OCI=1 go test -v -run TestNodeBuildHostileViteContainerE2E ./pkg/shape/nodebuild
func TestNodeBuildHostileViteContainerE2E(t *testing.T) {
	if os.Getenv("BASHY_TEST_REAL_OCI") != "1" {
		t.Skip("set BASHY_TEST_REAL_OCI=1 on the Linux test host to run real container E2E")
	}

	// Own isolated HOME/XDG/storage so we never touch any shared host state.
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("BASHY_HOME", filepath.Join(root, "bashy"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "xdg-runtime"))
	for _, d := range []string{"home", "bashy", "xdg-config", "xdg-data", "xdg-runtime"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Tiny zero-dependency lockfile + Vite-like build script (runs vite.config.mjs directly via node,
	// so the test needs no external npm registry access while exercising the real node:22-slim container).
	emptyLock := `{"name":"tiny-e2e","version":"1.0.0","lockfileVersion":3,"packages":{"":{"name":"tiny-e2e","version":"1.0.0"}}}`
	pkgJSON := `{"name":"tiny-e2e","version":"1.0.0","scripts":{"build":"node ./vite.config.mjs"}}`

	canary := filepath.Join(root, "home", "secret-canary.txt")
	if err := os.WriteFile(canary, []byte("HOST-SECRET-CANARY"), 0o600); err != nil {
		t.Fatal(err)
	}

	cacheRoot := filepath.Join(root, "cache")
	runner := DefaultRunner()

	image, _, err := ResolveImage("")
	if err != nil {
		t.Fatalf("resolve image: %v", err)
	}
	probe, err := runner.Probe(context.Background(), image)
	if err != nil {
		t.Fatalf("probe container engine: %v", err)
	}
	if !probe.EngineReady {
		t.Fatalf("container engine not ready: %s", probe.Reason)
	}
	if !probe.ImageCached {
		if err := PrepareEngine(context.Background(), "", image, probe, os.Stdout); err != nil {
			t.Fatalf("prepare image %s: %v", image, err)
		}
	}

	// 1. Clean tiny app builds dist/index.html and proves a synthetic host-only
	// environment variable is absent inside the container build (S-94).
	if !t.Run("clean build", func(t *testing.T) {
		const (
			hostMarkerName = "BASHY_S94_HOST_ENV_MARKER"
			hostMarkerVal  = "synthetic-host-only-marker-s94"
		)
		t.Setenv(hostMarkerName, hostMarkerVal)
		if got := os.Getenv(hostMarkerName); got != hostMarkerVal {
			t.Fatalf("host env marker not set: got %q", got)
		}
		t.Logf("host env marker set: %s=%s", hostMarkerName, hostMarkerVal)

		src := t.TempDir()
		out := filepath.Join(t.TempDir(), "dist")
		writeFiles(t, src, map[string]string{
			"package.json":      pkgJSON,
			"package-lock.json": emptyLock,
			"index.html":        "<!doctype html><html><body>hi</body></html>",
			"vite.config.mjs": `
import fs from 'node:fs';
const markerKey = 'BASHY_S94_HOST_ENV_MARKER';
const markerVal = 'synthetic-host-only-marker-s94';
const hasKey = Object.prototype.hasOwnProperty.call(process.env, markerKey);
const leaked = Object.entries(process.env).filter(([k, v]) => k === markerKey || String(v).includes(markerVal));
if (hasKey || leaked.length > 0) {
  console.error('S94_ENV_MARKER_LEAKED:', JSON.stringify({hasKey, leaked}));
  process.exit(99);
}
const keys = Object.keys(process.env).sort();
console.log('S94_ENV_CHECK: ' + markerKey + '=absent container_env_keys=' + keys.join(','));
fs.mkdirSync('dist', {recursive: true});
fs.writeFileSync('dist/index.html', '<!doctype html><h1>built</h1><!-- ' + markerKey + '=absent -->');
`,
		})
		res, err := Build(context.Background(), Spec{
			SrcDir: src, CacheRoot: cacheRoot, OutDir: out, AllowInstall: true, Runner: runner,
			Timeout: 120 * time.Second, MaxRSSBytes: 512 << 20, MaxProcs: 128,
		})
		if err != nil {
			t.Fatalf("clean build failed: %v", err)
		}
		t.Logf("clean build output:\n%s", strings.TrimSpace(res.BuildOutput))
		wantCheck := "S94_ENV_CHECK: " + hostMarkerName + "=absent"
		if !strings.Contains(res.BuildOutput, wantCheck) {
			t.Fatalf("build output missing %q:\n%s", wantCheck, res.BuildOutput)
		}
		if strings.Contains(res.BuildOutput, hostMarkerVal) {
			t.Fatalf("host env marker value leaked into build output:\n%s", res.BuildOutput)
		}
		b, err := os.ReadFile(filepath.Join(out, "index.html"))
		if err != nil || !strings.Contains(string(b), "built") || !strings.Contains(string(b), hostMarkerName+"=absent") {
			t.Fatalf("dist/index.html = %q err=%v", string(b), err)
		}
		if strings.Contains(string(b), hostMarkerVal) {
			t.Fatalf("host env marker value leaked into dist/index.html: %q", string(b))
		}
	}) {
		t.Fatal("aborting hostile subtests because clean build failed to populate cache/image")
	}

	// 2. Hostile vite.config reading outside /work must fail for the right reason (ENOENT).
	t.Run("hostile read outside work fails", func(t *testing.T) {
		src := t.TempDir()
		writeFiles(t, src, map[string]string{
			"package.json":      pkgJSON,
			"package-lock.json": emptyLock,
			"vite.config.mjs":   `import fs from 'node:fs'; fs.readFileSync(` + "`" + canary + "`" + `, 'utf8');`,
		})
		_, err := Build(context.Background(), Spec{
			SrcDir: src, CacheRoot: cacheRoot, AllowInstall: false, Runner: runner,
			Timeout: 30 * time.Second, MaxRSSBytes: 512 << 20, MaxProcs: 128,
		})
		if err == nil {
			t.Fatal("hostile read outside /work unexpectedly succeeded")
		}
		t.Logf("hostile read outside /work error: %v", err)
		if !strings.Contains(err.Error(), "ENOENT") {
			t.Fatalf("hostile read failed for wrong reason (want ENOENT): %v", err)
		}
	})

	// 3. Hostile vite.config opening outbound connection must fail for the right reason (network unreachable).
	t.Run("hostile network fails", func(t *testing.T) {
		src := t.TempDir()
		writeFiles(t, src, map[string]string{
			"package.json":      pkgJSON,
			"package-lock.json": emptyLock,
			"vite.config.mjs": `
import net from 'node:net';
const s = net.connect({host: '1.1.1.1', port: 443, timeout: 3000}, () => { process.exit(0); });
s.on('error', (err) => { console.error('HOSTILE_NET_ERROR:', err.code || err.message); process.exit(42); });
s.on('timeout', () => { console.error('HOSTILE_NET_ERROR: timeout'); process.exit(43); });
`,
		})
		_, err := Build(context.Background(), Spec{
			SrcDir: src, CacheRoot: cacheRoot, AllowInstall: false, Runner: runner,
			Timeout: 30 * time.Second, MaxRSSBytes: 512 << 20, MaxProcs: 128,
		})
		if err == nil {
			t.Fatal("hostile outbound connection unexpectedly succeeded")
		}
		t.Logf("hostile network error: %v", err)
		if !strings.Contains(err.Error(), "exit 42") || !strings.Contains(err.Error(), "HOSTILE_NET_ERROR:") {
			t.Fatalf("hostile network failed for wrong reason (want exit 42 + HOSTILE_NET_ERROR): %v", err)
		}
	})

	// 4. Hostile vite.config looping forever hits timeout and leaves no container.
	t.Run("timeout leaves no container", func(t *testing.T) {
		src := t.TempDir()
		writeFiles(t, src, map[string]string{
			"package.json":      pkgJSON,
			"package-lock.json": emptyLock,
			"vite.config.mjs":   `while (true) {}`,
		})
		_, err := Build(context.Background(), Spec{
			SrcDir: src, CacheRoot: cacheRoot, AllowInstall: false, Runner: runner,
			Timeout: 3 * time.Second, MaxRSSBytes: 512 << 20, MaxProcs: 128,
		})
		if err == nil || !strings.Contains(err.Error(), "timeout") {
			t.Fatalf("expected timeout error, got %v", err)
		}
		t.Logf("timeout error: %v", err)
		psOut, err := exec.Command(selfbin.Resolve(""), "oci", "ps", "-a", "--filter", "name=bashy-nodebuild-", "--format", "{{.Names}}").Output()
		if err != nil {
			t.Fatalf("oci ps failed: %v", err)
		}
		if strings.TrimSpace(string(psOut)) != "" {
			t.Fatalf("leftover containers after timeout: %q", string(psOut))
		}
	})

	// 5. Hostile vite.config filling memory hits memory limit inside container.
	t.Run("memory limit kills runaway allocation", func(t *testing.T) {
		src := t.TempDir()
		writeFiles(t, src, map[string]string{
			"package.json":      pkgJSON,
			"package-lock.json": emptyLock,
			"vite.config.mjs":   `const a = []; while (true) { a.push(Buffer.alloc(32 * 1024 * 1024, 1)); }`,
		})
		_, err := Build(context.Background(), Spec{
			SrcDir: src, CacheRoot: cacheRoot, AllowInstall: false, Runner: runner,
			Timeout: 30 * time.Second, MaxRSSBytes: 128 << 20, MaxProcs: 128,
		})
		if err == nil {
			t.Fatal("memory-bomb build unexpectedly succeeded")
		}
		t.Logf("memory limit error: %v", err)
		msg := err.Error()
		if !strings.Contains(msg, "exit 137") && !strings.Contains(msg, "exit 134") && !strings.Contains(strings.ToLower(msg), "killed") && !strings.Contains(strings.ToLower(msg), "memory") {
			t.Fatalf("memory-bomb failed for wrong reason (want OOM/killed/137/134): %v", err)
		}
	})
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
