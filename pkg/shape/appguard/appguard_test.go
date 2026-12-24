// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package appguard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every Go version this module names must be one the check fits. A Go bump
// that changes the function fails here, before it stops anyone's app.
func TestOverlayFitsEachGoVersion(t *testing.T) {
	mod, err := os.ReadFile("../../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	versions := map[string]bool{"local": true}
	for _, m := range regexp.MustCompile(`(?m)^(?:go |toolchain go)(\d+\.\d+(?:\.\d+)?)`).FindAllStringSubmatch(string(mod), -1) {
		v := m[1]
		if strings.Count(v, ".") == 1 {
			v += ".0"
		}
		versions["go"+v] = true
	}
	if len(versions) < 2 {
		t.Fatal("no Go version found in go.mod")
	}
	for v := range versions {
		t.Run(v, func(t *testing.T) {
			dir := t.TempDir()
			run := func(tool, toolchain, goroot string, args ...string) []byte {
				t.Helper()
				cmd := exec.Command(tool, args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+toolchain, "GOWORK=off", "GOFLAGS=")
				if goroot != "" {
					cmd.Env = append(cmd.Env, "GOROOT="+goroot)
				}
				var stderr strings.Builder
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("go %v: %v\n%s", args, err, &stderr)
				}
				return out
			}
			var env struct{ GOROOT, GOMODCACHE string }
			if err := json.Unmarshal(run("go", v, "", "env", "-json", "GOROOT", "GOMODCACHE"), &env); err != nil {
				t.Fatal(err)
			}
			root, unlink, err := Outside(env.GOROOT, env.GOMODCACHE, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unlink()
			overlay, err := Overlay(root, dir)
			if err != nil {
				t.Fatal(err)
			}
			run(filepath.Join(root, "bin", "go"), "local", root, "build", "-overlay", overlay, "net/http")
		})
	}
}

func TestOverlayStopsOnAnUnknownToolchain(t *testing.T) {
	for name, body := range map[string]string{"changed": "package http\n", "twice": hook + hook, "missing": ""} {
		t.Run(name, func(t *testing.T) {
			root, out := t.TempDir(), t.TempDir()
			if body != "" {
				dir := filepath.Join(root, "src", "net", "http")
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "server.go"), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			_, err := Overlay(root, out)
			if err == nil || !strings.Contains(err.Error(), "Fix:") {
				t.Fatalf("want a refusal that names the fix, got %v", err)
			}
			if left, _ := os.ReadDir(out); len(left) != 0 {
				t.Fatalf("a refused overlay left files: %v", left)
			}
		})
	}
}

func TestProbeWantsTheCheckItself(t *testing.T) {
	for name, tc := range map[string]struct {
		h  http.HandlerFunc
		ok bool
	}{
		"answers":          {func(w http.ResponseWriter, _ *http.Request) {}, false},
		"own refusal only": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, false},
		"the check": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(refusedHeader, "refused")
			w.WriteHeader(http.StatusForbidden)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()
			err := Probe(context.Background(), strings.TrimPrefix(srv.URL, "http://"))
			if (err == nil) != tc.ok || err != nil && !errors.Is(err, ErrUnprotected) {
				t.Fatalf("probe: %v", err)
			}
		})
	}
}

func TestOutsideLeavesTheToolchain(t *testing.T) {
	cache := t.TempDir()
	root := filepath.Join(cache, "toolchain")
	keep := filepath.Join(root, "src", "keep.go")
	if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _, err := Outside(root, filepath.Join(cache, "other"), t.TempDir()); err != nil || got != root {
		t.Fatalf("a toolchain outside the cache moved: %s %v", got, err)
	}
	got, unlink, err := Outside(root, cache, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(got, "src", "keep.go")); err != nil || strings.HasPrefix(got, cache) {
		t.Fatalf("link %s: %v", got, err)
	}
	unlink()
	if _, err := os.Lstat(got); !os.IsNotExist(err) {
		t.Fatalf("link left: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("removing the link touched the toolchain: %v", err)
	}
}
