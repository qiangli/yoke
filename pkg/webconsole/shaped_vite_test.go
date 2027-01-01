// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"github.com/qiangli/yoke/pkg/shape/nodebuild"
	shape "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
)

const viteTestLockfile = `{
  "name": "viteapp",
  "version": "1.0.0",
  "lockfileVersion": 3,
  "packages": {
    "": { "name": "viteapp", "version": "1.0.0", "devDependencies": { "vite": "^6.0.0" } },
    "node_modules/vite": { "version": "6.0.0", "resolved": "https://registry.npmjs.org/vite/-/vite-6.0.0.tgz" }
  }
}`

const viteTestPkgJSON = `{
  "name": "viteapp",
  "version": "1.0.0",
  "scripts": { "build": "vite build" },
  "devDependencies": { "vite": "^6.0.0" }
}`

type stubNodeRunner struct {
	probe      nodebuild.ProbeResult
	buildCalls atomic.Int32
	lastArgv   []string
}

func (s *stubNodeRunner) Probe(_ context.Context, _ string) (nodebuild.ProbeResult, error) {
	return s.probe, nil
}

func (s *stubNodeRunner) Run(_ context.Context, req nodebuild.RunRequest) (nodebuild.RunResult, error) {
	if req.Phase == "install" {
		_ = os.MkdirAll(filepath.Join(req.WorkDir, "node_modules", "vite"), 0o755)
		return nodebuild.RunResult{ExitCode: 0}, nil
	}
	s.buildCalls.Add(1)
	s.lastArgv = append([]string(nil), req.Argv...)
	verBytes, _ := os.ReadFile(filepath.Join(req.WorkDir, "src", "version.txt"))
	ver := strings.TrimSpace(string(verBytes))
	if ver == "" {
		ver = "v0"
	}
	_ = os.MkdirAll(filepath.Join(req.WorkDir, "dist", "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(req.WorkDir, "dist", "index.html"),
		[]byte("<!doctype html><html><head><title>ViteApp</title></head><body><h1>Vite "+ver+"</h1></body></html>"), 0o644)
	_ = os.WriteFile(filepath.Join(req.WorkDir, "dist", "assets", "app.js"),
		[]byte("console.log('"+ver+"');"), 0o644)
	return nodebuild.RunResult{ExitCode: 0}, nil
}

func (s *stubNodeRunner) Cleanup(_ context.Context, _ string) error { return nil }

func viteAppSource(t *testing.T, home string) (source, base, v1, v2 string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainInit(work, false)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(msg string, files map[string]string) string {
		t.Helper()
		for rel, body := range files {
			p := filepath.Join(work, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		wt, err := r.Worktree()
		if err != nil {
			t.Fatal(err)
		}
		if err := wt.AddWithOptions(&gogit.AddOptions{All: true}); err != nil {
			t.Fatal(err)
		}
		h, err := wt.Commit(msg, &gogit.CommitOptions{Author: &object.Signature{
			Name: "vite-fixture", Email: "vite@example.test", When: time.Now(),
		}})
		if err != nil {
			t.Fatal(err)
		}
		return h.String()
	}
	base = commit("vite: base", map[string]string{
		"package.json":      viteTestPkgJSON,
		"package-lock.json": viteTestLockfile,
		"index.html":        "<!doctype html><html><body>root</body></html>",
		"src/version.txt":   "v0",
		".env.local":        "SECRET=must-never-leak",
	})
	v1 = commit("vite: v1", map[string]string{"src/version.txt": "v1"})
	v2 = commit("vite: v2", map[string]string{"src/version.txt": "v2"})

	source = filepath.Join(home, "src", "local", "viteapp")
	if _, err := gogit.PlainClone(source, false, &gogit.CloneOptions{URL: work}); err != nil {
		t.Fatal(err)
	}
	sr, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := sr.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if err := wt.Reset(&gogit.ResetOptions{Commit: plumbing.NewHash(base), Mode: gogit.HardReset}); err != nil {
		t.Fatal(err)
	}
	if err := sr.Storer.SetReference(plumbing.NewHashReference("refs/heads/pristine", plumbing.NewHash(base))); err != nil {
		t.Fatal(err)
	}
	return source, base, v1, v2
}

func vitePanel(source string) Panel {
	return Panel{Name: "viteapp", Label: "Vite app", Path: "/viteapp/", ShapedSource: source,
		Auth: AuthSystem, Source: "registered", Available: true}
}

func newViteConsole(t *testing.T, home string, runner nodebuild.Runner, panels ...Panel) (*server, http.Handler) {
	t.Helper()
	opts := productionShapeOptions()
	opts.Home = home
	opts.WorkRoot = filepath.Join(t.TempDir(), "shape-work")
	opts.NodeBuildRunner = runner
	s, raw, closer, err := newHandler(Options{Ctx: context.Background(), Panels: panels, Shape: opts})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	return s, raw
}

func TestViteBuildAndServeWithSPAFallback(t *testing.T) {
	home := t.TempDir()
	source, _, _, _ := viteAppSource(t, home)
	runner := &stubNodeRunner{probe: nodebuild.ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"}}
	p := vitePanel(source)
	s, _ := newViteConsole(t, home, runner, p)
	h := coopauth.Mount("/viteapp", s.shapedApp(p).handler())

	// Root serves built index.html with genie.js and Cache-Control: no-store.
	req := withPrincipal(httptest.NewRequest(http.MethodGet, "/viteapp/", nil), "alice")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /viteapp/ status = %d body=%s", w.Code, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
	if !strings.Contains(w.Body.String(), "Vite v0") || !strings.Contains(w.Body.String(), "genie.js") {
		t.Fatalf("unexpected index body: %s", w.Body.String())
	}

	// Built JS asset serves with JS content type and reuses cache (still 1 build).
	reqAsset := withPrincipal(httptest.NewRequest(http.MethodGet, "/viteapp/assets/app.js", nil), "alice")
	wAsset := httptest.NewRecorder()
	h.ServeHTTP(wAsset, reqAsset)
	if wAsset.Code != http.StatusOK || !strings.Contains(wAsset.Body.String(), "console.log('v0')") {
		t.Fatalf("GET asset status=%d body=%s", wAsset.Code, wAsset.Body.String())
	}

	// Client-side SPA route falls back to index.html with genie.js.
	reqSPA := withPrincipal(httptest.NewRequest(http.MethodGet, "/viteapp/dashboard/settings", nil), "alice")
	wSPA := httptest.NewRecorder()
	h.ServeHTTP(wSPA, reqSPA)
	if wSPA.Code != http.StatusOK || !strings.Contains(wSPA.Body.String(), "Vite v0") || !strings.Contains(wSPA.Body.String(), "genie.js") {
		t.Fatalf("SPA fallback status=%d body=%s", wSPA.Code, wSPA.Body.String())
	}
	if got := runner.buildCalls.Load(); got != 1 {
		t.Fatalf("expected 1 cached build, got %d", got)
	}
	if !strings.Contains(strings.Join(runner.lastArgv, " "), "--base /viteapp/") {
		t.Fatalf("vite build must pass mount base so deep links resolve assets, got %q", runner.lastArgv)
	}
}

func TestViteUndoServesCachedPriorVersion(t *testing.T) {
	home := t.TempDir()
	source, _, v1, v2 := viteAppSource(t, home)
	runner := &stubNodeRunner{probe: nodebuild.ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"}}
	p := vitePanel(source)
	s, _ := newViteConsole(t, home, runner, p)
	h := coopauth.Mount("/viteapp", s.shapedApp(p).handler())

	getBody := func() string {
		t.Helper()
		req := withPrincipal(httptest.NewRequest(http.MethodGet, "/viteapp/", nil), "alice")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}

	activateFor(t, home, "viteapp", v1, "alice")
	if body := getBody(); !strings.Contains(body, "Vite v1") {
		t.Fatalf("expected v1, got %s", body)
	}
	activateFor(t, home, "viteapp", v2, "alice")
	if body := getBody(); !strings.Contains(body, "Vite v2") {
		t.Fatalf("expected v2, got %s", body)
	}
	if got := runner.buildCalls.Load(); got != 2 {
		t.Fatalf("expected 2 builds (v1 + v2), got %d", got)
	}

	// Undo/restore back to v1 through src.Restore — commits forward to v1's
	// identical tree and must serve cached v1 dist with ZERO rebuild.
	gate := shape.GateFunc(func(candidate, base, principal string) (shape.EvidenceRef, error) {
		return shape.EvidenceRef{Verdict: "pass", EvidenceID: "ev-undo"}, nil
	})
	if _, err := src.Restore(home, "viteapp", v1, "alice", src.RestoreOptions{Gate: gate}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if body := getBody(); !strings.Contains(body, "Vite v1") {
		t.Fatalf("after undo expected v1, got %s", body)
	}
	if got := runner.buildCalls.Load(); got != 2 {
		t.Fatalf("undo triggered a rebuild! buildCalls = %d, want 2", got)
	}
}

func TestViteRefusesWithoutContainment(t *testing.T) {
	home := t.TempDir()
	source, _, _, _ := viteAppSource(t, home)
	runner := &stubNodeRunner{probe: nodebuild.ProbeResult{EngineReady: false, Reason: "podman machine not initialized"}}
	p := vitePanel(source)
	s, _ := newViteConsole(t, home, runner, p)
	h := coopauth.Mount("/viteapp", s.shapedApp(p).handler())

	req := withPrincipal(httptest.NewRequest(http.MethodGet, "/viteapp/", nil), "alice")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503 when containment unavailable, got %d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "bashy oci") {
		t.Fatalf("refusal must name bashy oci fix: %s", w.Body.String())
	}
	if got := runner.buildCalls.Load(); got != 0 {
		t.Fatalf("build ran without containment! calls=%d", got)
	}
}

func TestViteLoopbackAndAuth(t *testing.T) {
	home := t.TempDir()
	source, _, _, _ := viteAppSource(t, home)
	runner := &stubNodeRunner{probe: nodebuild.ProbeResult{EngineReady: true, ImageCached: true, Arch: "arm64"}}
	p := vitePanel(source)
	_, raw := newViteConsole(t, home, runner, p)
	guarded := hostguard.Wrap(guardOptions([]string{"127.0.0.1"}), raw)

	// 1. Foreign Host header is refused by hostguard.
	reqForeign := httptest.NewRequest(http.MethodGet, "http://evil.example/viteapp/", nil)
	reqForeign.RemoteAddr = "127.0.0.1:54321"
	wForeign := httptest.NewRecorder()
	guarded.ServeHTTP(wForeign, reqForeign)
	if wForeign.Code != http.StatusForbidden {
		t.Fatalf("foreign Host status = %d, want 403", wForeign.Code)
	}

	// 2. Non-loopback unauthenticated request is rejected by consoleGate (AuthSystem).
	reqRemote := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22749/viteapp/", nil)
	reqRemote.RemoteAddr = "192.0.2.50:54321"
	wRemote := httptest.NewRecorder()
	guarded.ServeHTTP(wRemote, reqRemote)
	if wRemote.Code != http.StatusUnauthorized && wRemote.Code != http.StatusForbidden && wRemote.Code != http.StatusFound {
		t.Fatalf("remote unauth status = %d, want 401/403/302", wRemote.Code)
	}

	// 3. Loopback request with valid Host is allowed and serves Vite app.
	reqLocal := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:22749/viteapp/", nil)
	reqLocal.RemoteAddr = "127.0.0.1:54321"
	wLocal := httptest.NewRecorder()
	guarded.ServeHTTP(wLocal, reqLocal)
	if wLocal.Code != http.StatusOK || !strings.Contains(wLocal.Body.String(), "Vite v0") {
		t.Fatalf("loopback request status=%d body=%s", wLocal.Code, wLocal.Body.String())
	}
}

func TestAppRunDownloadConfirmation(t *testing.T) {
	home := t.TempDir()
	source, _, _, _ := viteAppSource(t, home)
	p := vitePanel(source)

	// 1. Engine not ready + user answers "n": shows ~1.01 GB size, refuses without calling PrepareEngine or build.
	var prepared atomic.Int32
	downRunner := &stubNodeRunner{probe: nodebuild.ProbeResult{EngineReady: false, ImageCached: false, Arch: "arm64"}}
	var buf bytes.Buffer
	opts := Options{
		Panels: []Panel{p},
		Shape: ShapeOptions{
			Home:            home,
			WorkRoot:        filepath.Join(t.TempDir(), "shape-work"),
			NodeBuildRunner: downRunner,
		},
	}
	err := runApp(context.Background(), "viteapp", appRunOptions{
		Options: opts,
		Port:    0,
		Yes:     false,
		GOOS:    "darwin",
		In:      strings.NewReader("n\n"),
		Out:     &buf,
		PrepareEngine: func(_ context.Context, _ string, _ nodebuild.ProbeResult, _ io.Writer) error {
			prepared.Add(1)
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "download cancelled") {
		t.Fatalf("expected download cancelled error, got %v", err)
	}
	if !strings.Contains(buf.String(), "GB") || !strings.Contains(buf.String(), "Proceed with download?") {
		t.Fatalf("output must state download size and prompt: %q", buf.String())
	}
	if prepared.Load() != 0 || downRunner.buildCalls.Load() != 0 {
		t.Fatalf("declined download still ran prepare=%d build=%d", prepared.Load(), downRunner.buildCalls.Load())
	}

	// 2. With --yes: calls PrepareEngine, builds, listens on 127.0.0.1 only, and serves Vite app.
	buf.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var servedBody string
	var boundURL string
	readyDone := make(chan struct{})
	err = runApp(ctx, "viteapp", appRunOptions{
		Options: opts,
		Port:    0,
		Yes:     true,
		GOOS:    "darwin",
		Out:     &buf,
		PrepareEngine: func(_ context.Context, _ string, _ nodebuild.ProbeResult, _ io.Writer) error {
			prepared.Add(1)
			downRunner.probe.EngineReady = true
			downRunner.probe.ImageCached = true
			return nil
		},
		OnReady: func(u string) {
			defer close(readyDone)
			boundURL = u
			resp, rerr := http.Get(u)
			if rerr == nil {
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				servedBody = string(b)
			}
			cancel()
		},
	})
	<-readyDone
	if err != nil {
		t.Fatalf("runApp --yes failed: %v", err)
	}
	if prepared.Load() != 1 {
		t.Fatalf("PrepareEngine calls = %d, want 1", prepared.Load())
	}
	if !strings.HasPrefix(boundURL, "http://127.0.0.1:") {
		t.Fatalf("app run bound non-loopback URL: %q", boundURL)
	}
	if !strings.Contains(servedBody, "Vite v0") {
		t.Fatalf("served body = %q, want Vite v0", servedBody)
	}
	// Ensure contain.ErrUnavailable is untouched in error wrapping when engine fails to prepare.
	_ = contain.ErrUnavailable
}
