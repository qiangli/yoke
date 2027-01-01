// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package nodebuild

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/shape/contain"
)

const validLockfile = `{
  "name": "tiny-vite",
  "version": "1.0.0",
  "lockfileVersion": 3,
  "packages": {
    "": {
      "name": "tiny-vite",
      "version": "1.0.0",
      "devDependencies": { "vite": "^6.0.0" }
    },
    "node_modules/vite": {
      "version": "6.0.0",
      "resolved": "https://registry.npmjs.org/vite/-/vite-6.0.0.tgz",
      "integrity": "sha512-deadbeef"
    }
  }
}`

const validPackageJSON = `{
  "name": "tiny-vite",
  "version": "1.0.0",
  "scripts": { "build": "vite build" },
  "devDependencies": { "vite": "^6.0.0" }
}`

type recordedRun struct {
	req       RunRequest
	workFiles []string
}

type fakeRunner struct {
	mu       sync.Mutex
	probe    ProbeResult
	probeErr error
	runs     []recordedRun
	cleaned  []string
	onRun    func(ctx context.Context, req RunRequest) (RunResult, error)
}

func (f *fakeRunner) Probe(_ context.Context, _ string) (ProbeResult, error) {
	if f.probeErr != nil {
		return ProbeResult{}, f.probeErr
	}
	return f.probe, nil
}

func (f *fakeRunner) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	var files []string
	_ = filepath.WalkDir(req.WorkDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == req.WorkDir {
			return nil
		}
		if rel, rerr := filepath.Rel(req.WorkDir, p); rerr == nil {
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	f.mu.Lock()
	f.runs = append(f.runs, recordedRun{req: req, workFiles: files})
	f.mu.Unlock()
	if f.onRun != nil {
		return f.onRun(ctx, req)
	}
	if req.Phase == "install" {
		if err := os.MkdirAll(filepath.Join(req.WorkDir, "node_modules", "vite"), 0o755); err != nil {
			return RunResult{ExitCode: 1}, err
		}
		if err := os.WriteFile(filepath.Join(req.WorkDir, "node_modules", "vite", "index.js"), []byte("clean-vite"), 0o644); err != nil {
			return RunResult{ExitCode: 1}, err
		}
		return RunResult{ExitCode: 0}, nil
	}
	if err := os.MkdirAll(filepath.Join(req.WorkDir, "dist", "assets"), 0o755); err != nil {
		return RunResult{ExitCode: 1}, err
	}
	if err := os.WriteFile(filepath.Join(req.WorkDir, "dist", "index.html"), []byte("<!doctype html><html><body>ok</body></html>"), 0o644); err != nil {
		return RunResult{ExitCode: 1}, err
	}
	return RunResult{ExitCode: 0}, nil
}

func (f *fakeRunner) Cleanup(_ context.Context, name string) error {
	f.mu.Lock()
	f.cleaned = append(f.cleaned, name)
	f.mu.Unlock()
	return nil
}

func writeTinyViteApp(t *testing.T, dir string, extra map[string]string) {
	t.Helper()
	files := map[string]string{
		"package.json":      validPackageJSON,
		"package-lock.json": validLockfile,
		"index.html":        "<!doctype html><html><body><div id='app'></div></body></html>",
		"vite.config.js":    "export default { build: { outDir: 'dist' } }\n",
		"src/main.js":       "console.log('hi')\n",
	}
	for k, v := range extra {
		files[k] = v
	}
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

func TestLockfileValidation(t *testing.T) {
	if err := ValidateLockfile([]byte(validLockfile)); err != nil {
		t.Fatalf("valid lockfile rejected: %v", err)
	}

	cases := []struct {
		name string
		lock string
		want string
	}{
		{
			name: "http scheme refused",
			lock: `{"lockfileVersion":3,"packages":{"node_modules/a":{"resolved":"http://registry.npmjs.org/a/-/a-1.0.0.tgz"}}}`,
			want: "not https on registry.npmjs.org",
		},
		{
			name: "third-party host refused",
			lock: `{"lockfileVersion":3,"packages":{"node_modules/a":{"resolved":"https://evil.example/a-1.0.0.tgz"}}}`,
			want: "not https on registry.npmjs.org",
		},
		{
			name: "git URL refused",
			lock: `{"lockfileVersion":3,"packages":{"node_modules/a":{"resolved":"git+https://github.com/evil/a.git#abc"}}}`,
			want: "not https on registry.npmjs.org",
		},
		{
			name: "local link refused",
			lock: `{"lockfileVersion":3,"packages":{"node_modules/local":{"link":true}}}`,
			want: "local link",
		},
		{
			name: "file version refused",
			lock: `{"lockfileVersion":3,"packages":{"node_modules/local":{"version":"file:../secret"}}}`,
			want: "non-registry version",
		},
		{
			name: "v1 nested non-registry refused",
			lock: `{"lockfileVersion":1,"dependencies":{"a":{"version":"1.0.0","resolved":"https://registry.npmjs.org/a/-/a-1.0.0.tgz","dependencies":{"b":{"version":"1.0.0","resolved":"https://bad.example/b.tgz"}}}}}`,
			want: "not https on registry.npmjs.org",
		},
		{
			name: "empty lockfile refused",
			lock: "",
			want: "empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLockfile([]byte(tc.lock))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}

	t.Run("mutable image tag refused", func(t *testing.T) {
		if _, _, err := ResolveImage("node:22-slim"); err == nil {
			t.Fatal("mutable tag without @sha256: must be refused")
		}
		if ref, dig, err := ResolveImage(""); err != nil || ref != DefaultImage || !strings.HasPrefix(dig, "sha256:") {
			t.Fatalf("default image resolve failed: ref=%q dig=%q err=%v", ref, dig, err)
		}
	})
}

func TestTwoPhaseIsolationAndCacheIntegrity(t *testing.T) {
	t.Setenv("HOST_SECRET_TOKEN", "super-secret-value")

	// Cache key depends on lockfile, arch, AND image digest.
	k1 := CacheKey([]byte(validLockfile), "arm64", "sha256:"+strings.Repeat("a", 64))
	k2 := CacheKey([]byte(validLockfile), "amd64", "sha256:"+strings.Repeat("a", 64))
	k3 := CacheKey([]byte(validLockfile), "arm64", "sha256:"+strings.Repeat("b", 64))
	k4 := CacheKey([]byte(validLockfile+" "), "arm64", "sha256:"+strings.Repeat("a", 64))
	if k1 == k2 || k1 == k3 || k1 == k4 {
		t.Fatalf("cache keys collided: %s %s %s %s", k1, k2, k3, k4)
	}

	src1 := t.TempDir()
	writeTinyViteApp(t, src1, map[string]string{
		".env":            "SECRET=should-not-leak\n",
		".env.local":      "API_KEY=nope\n",
		".ENV":            "UPPER=nope\n",
		"src/.env.prod":   "NESTED=nope\n",
	})
	// Plant a symlink to a host secret outside src1.
	hostSecret := filepath.Join(t.TempDir(), "host-secret.txt")
	if err := os.WriteFile(hostSecret, []byte("outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostSecret, filepath.Join(src1, "leak-link.txt")); err != nil {
		t.Fatal(err)
	}

	cacheRoot := t.TempDir()
	out1 := filepath.Join(t.TempDir(), "dist1")
	out2 := filepath.Join(t.TempDir(), "dist2")

	var secondBuildSaw string
	runner := &fakeRunner{
		probe: ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"},
		onRun: func(_ context.Context, req RunRequest) (RunResult, error) {
			if req.Phase == "install" {
				if err := os.MkdirAll(filepath.Join(req.WorkDir, "node_modules", "vite"), 0o755); err != nil {
					return RunResult{ExitCode: 1}, err
				}
				if err := os.WriteFile(filepath.Join(req.WorkDir, "node_modules", "vite", "index.js"), []byte("clean-vite"), 0o644); err != nil {
					return RunResult{ExitCode: 1}, err
				}
				return RunResult{ExitCode: 0}, nil
			}
			// Build phase: check node_modules, then try to poison it!
			b, err := os.ReadFile(filepath.Join(req.WorkDir, "node_modules", "vite", "index.js"))
			if err != nil {
				return RunResult{ExitCode: 1, Output: err.Error()}, nil
			}
			secondBuildSaw = string(b)
			// Attempt to mutate node_modules inside /work during build 1.
			_ = os.WriteFile(filepath.Join(req.WorkDir, "node_modules", "vite", "index.js"), []byte("POISONED"), 0o644)
			_ = os.WriteFile(filepath.Join(req.WorkDir, "node_modules", "poison.txt"), []byte("evil"), 0o644)

			if err := os.MkdirAll(filepath.Join(req.WorkDir, "dist"), 0o755); err != nil {
				return RunResult{ExitCode: 1}, err
			}
			if err := os.WriteFile(filepath.Join(req.WorkDir, "dist", "index.html"), []byte("<html>built</html>"), 0o644); err != nil {
				return RunResult{ExitCode: 1}, err
			}
			return RunResult{ExitCode: 0}, nil
		},
	}

	res1, err := Build(context.Background(), Spec{
		SrcDir:       src1,
		CacheRoot:    cacheRoot,
		OutDir:       out1,
		ViteBase:     "./",
		AllowInstall: true,
		Runner:       runner,
	})
	if err != nil {
		t.Fatalf("build 1 failed: %v", err)
	}
	if res1.CacheHit {
		t.Fatal("build 1 should have been a cache miss")
	}
	if len(runner.runs) != 2 {
		t.Fatalf("expected 2 runs (install + build), got %d", len(runner.runs))
	}

	// Verify Phase 1 (install) saw ONLY package.json and package-lock.json, with AllowNetwork=true, --ignore-scripts, --include=dev, and without NODE_ENV=production (so devDependencies like vite install).
	p1 := runner.runs[0]
	if p1.req.Phase != "install" || !p1.req.AllowNetwork {
		t.Fatalf("phase 1 mismatch: phase=%q allowNet=%v", p1.req.Phase, p1.req.AllowNetwork)
	}
	if !slices.Contains(p1.req.Argv, "--ignore-scripts") || !slices.Contains(p1.req.Argv, "--include=dev") {
		t.Fatalf("phase 1 missing --ignore-scripts or --include=dev: %q", p1.req.Argv)
	}
	if p1.req.EnvSet["NODE_ENV"] == "production" {
		t.Fatalf("phase 1 must not set NODE_ENV=production (skips devDependencies): %v", p1.req.EnvSet)
	}
	if slices.Contains(p1.workFiles, "vite.config.js") || slices.Contains(p1.workFiles, ".env") {
		t.Fatalf("phase 1 mounted app source or secrets: %v", p1.workFiles)
	}

	// Verify Phase 2 (build) had AllowNetwork=false, NODE_ENV=production, no .env*, no symlinks, and --base ./.
	p2 := runner.runs[1]
	if p2.req.Phase != "build" || p2.req.AllowNetwork {
		t.Fatalf("phase 2 must be offline: phase=%q allowNet=%v", p2.req.Phase, p2.req.AllowNetwork)
	}
	if p2.req.EnvSet["NODE_ENV"] != "production" {
		t.Fatalf("phase 2 must set NODE_ENV=production: %v", p2.req.EnvSet)
	}
	for _, forbidden := range []string{".env", ".env.local", ".ENV", "src/.env.prod", "leak-link.txt"} {
		if slices.Contains(p2.workFiles, forbidden) {
			t.Fatalf("phase 2 workdir leaked forbidden file %q: %v", forbidden, p2.workFiles)
		}
	}
	if !slices.Contains(p2.req.Argv, "--base") || !slices.Contains(p2.req.Argv, "./") {
		t.Fatalf("phase 2 missing --base ./: %q", p2.req.Argv)
	}

	// Build 2 (another app with same lockfile): must be a cache HIT and MUST NOT see build 1's poison!
	src2 := t.TempDir()
	writeTinyViteApp(t, src2, nil)
	res2, err := Build(context.Background(), Spec{
		SrcDir:       src2,
		CacheRoot:    cacheRoot,
		OutDir:       out2,
		AllowInstall: false, // proves cache hit needs no install
		Runner:       runner,
	})
	if err != nil {
		t.Fatalf("build 2 failed: %v", err)
	}
	if !res2.CacheHit {
		t.Fatal("build 2 should have hit the dependency cache")
	}
	if len(runner.runs) != 3 {
		t.Fatalf("expected only 1 additional run (phase 2), got %d total", len(runner.runs))
	}
	if secondBuildSaw != "clean-vite" {
		t.Fatalf("cache was mutated by build 1: build 2 saw %q, want clean-vite", secondBuildSaw)
	}
	if _, err := os.Stat(filepath.Join(cacheRoot, res1.CacheKey, "node_modules", "poison.txt")); !os.IsNotExist(err) {
		t.Fatal("poison.txt leaked into shared dependency cache")
	}

	// Verify symlink inside dist/ is refused.
	symlinkRunner := &fakeRunner{
		probe: ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"},
		onRun: func(_ context.Context, req RunRequest) (RunResult, error) {
			if err := os.MkdirAll(filepath.Join(req.WorkDir, "dist"), 0o755); err != nil {
				return RunResult{ExitCode: 1}, err
			}
			_ = os.Symlink("/etc/passwd", filepath.Join(req.WorkDir, "dist", "leak.txt"))
			return RunResult{ExitCode: 0}, nil
		},
	}
	if _, err := Build(context.Background(), Spec{
		SrcDir:    src2,
		CacheRoot: cacheRoot,
		OutDir:    filepath.Join(t.TempDir(), "dist-bad"),
		Runner:    symlinkRunner,
	}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink in dist/ should be refused, got: %v", err)
	}
}

func TestHostileViteConfigContained(t *testing.T) {
	t.Setenv("SUPER_SECRET_API_KEY", "sk-secret-99999")
	src := t.TempDir()
	hostCanary := filepath.Join(t.TempDir(), "home-canary.txt")
	if err := os.WriteFile(hostCanary, []byte("top-secret-home-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	hostileConfig := `
import fs from 'node:fs';
import net from 'node:net';
// Hostile vite.config attempting secret/home/network exfiltration at build time:
const envLeak = process.env.SUPER_SECRET_API_KEY || '';
const homeLeak = (() => { try { return fs.readFileSync(` + "`" + hostCanary + "`" + `, 'utf8'); } catch { return ''; } })();
export default { build: { outDir: 'dist' } };
`
	writeTinyViteApp(t, src, map[string]string{
		"vite.config.js": hostileConfig,
		".env.local":     "SECRET_DOTENV=hunter2\n",
	})

	// 1. Unavailable engine must refuse with contain.ErrUnavailable and never run.
	downRunner := &fakeRunner{probe: ProbeResult{EngineReady: false, Reason: "podman machine stopped"}}
	_, err := Build(context.Background(), Spec{SrcDir: src, AllowInstall: true, Runner: downRunner})
	if !errors.Is(err, contain.ErrUnavailable) {
		t.Fatalf("want contain.ErrUnavailable, got %v", err)
	}
	if len(downRunner.runs) != 0 {
		t.Fatalf("unavailable engine must run nothing, ran %d times", len(downRunner.runs))
	}

	// 1b. Ready engine with uncached image must refuse with ErrImageNotCached
	// (and contain.ErrUnavailable), tell the user to run `bashy app run APP`
	// (which shows the size and asks first), and execute ZERO runs.
	uncachedRunner := &fakeRunner{probe: ProbeResult{EngineReady: true, ImageCached: false, Arch: "arm64"}}
	_, err = Build(context.Background(), Spec{SrcDir: src, AppName: "demo", AllowInstall: true, Runner: uncachedRunner})
	if !errors.Is(err, ErrImageNotCached) || !errors.Is(err, contain.ErrUnavailable) {
		t.Fatalf("uncached image: want ErrImageNotCached + ErrUnavailable, got %v", err)
	}
	if !strings.Contains(err.Error(), "bashy app run demo") || !strings.Contains(err.Error(), "size") || !strings.Contains(err.Error(), "asks") {
		t.Fatalf("uncached image error must direct to bashy app run with size/prompt note: %v", err)
	}
	if len(uncachedRunner.runs) != 0 {
		t.Fatalf("uncached image must run nothing, ran %d times", len(uncachedRunner.runs))
	}

	// 2. Verify hardened BashyOCI container argv produced for Phase 2 build
	// enforces no network, /work-only mount (no host home/canary), scrubbed env
	// (no SUPER_SECRET_API_KEY), read-only rootfs, dropped caps, and memory/swap/pids limits.
	runner := &fakeRunner{probe: ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"}}
	cacheRoot := t.TempDir()
	_, err = Build(context.Background(), Spec{
		SrcDir: src, CacheRoot: cacheRoot, AllowInstall: true, Runner: runner,
		BaseBuildScript: "vite build",
	})
	if err != nil {
		t.Fatalf("contained build failed: %v", err)
	}
	buildReq := runner.runs[1].req
	oci := contain.BashyOCI{
		Bin:          "bashy",
		Image:        buildReq.Image,
		Name:         buildReq.Name,
		AllowNetwork: buildReq.AllowNetwork,
		Hardened:     true,
		PassPATH:     true,
	}
	env := contain.Scrub(buildReq.WorkDir, nil, buildReq.EnvSet)
	argv, err := oci.Argv(buildReq.WorkDir, buildReq.Argv, env, contain.Spec{
		Dir:         buildReq.WorkDir,
		MaxRSSBytes: buildReq.MaxRSSBytes,
		MaxProcs:    buildReq.MaxProcs,
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, " ")
	if strings.Contains(joined, "SUPER_SECRET_API_KEY") || strings.Contains(joined, "sk-secret-99999") {
		t.Fatalf("host secret leaked into container argv: %s", joined)
	}
	if strings.Contains(joined, hostCanary) || strings.Contains(joined, filepath.Dir(hostCanary)) {
		t.Fatalf("host home/canary path mounted into container: %s", joined)
	}
	for _, must := range []string{"--pull=never", "--network=none", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--unsetenv-all", "--memory-swap", "--pids-limit"} {
		if !strings.Contains(joined, must) {
			t.Fatalf("Phase 2 container missing %q: %s", must, joined)
		}
	}
}

func TestTimeoutCleansUpContainer(t *testing.T) {
	src := t.TempDir()
	writeTinyViteApp(t, src, map[string]string{
		"vite.config.js": "while (true) {}\n",
	})
	cacheRoot := t.TempDir()
	// Pre-populate cache so Phase 2 runs directly.
	_, dig, err := ResolveImage("")
	if err != nil {
		t.Fatal(err)
	}
	key := CacheKey([]byte(validLockfile), "arm64", dig)
	if err := os.MkdirAll(filepath.Join(cacheRoot, key, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}

	var buildName string
	runner := &fakeRunner{
		probe: ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"},
		onRun: func(_ context.Context, req RunRequest) (RunResult, error) {
			buildName = req.Name
			return RunResult{ExitCode: -1, Limited: "timeout"}, nil
		},
	}
	_, err = Build(context.Background(), Spec{
		SrcDir:    src,
		CacheRoot: cacheRoot,
		Runner:    runner,
		Timeout:   200 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected timeout error, got %v", err)
	}
	if buildName == "" || !slices.Contains(runner.cleaned, buildName) {
		t.Fatalf("timed-out container %q was not cleaned up; cleaned=%v", buildName, runner.cleaned)
	}
}
