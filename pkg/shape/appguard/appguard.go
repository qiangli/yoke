// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

// Package appguard lets only the console say who a caller of a shaped app's
// own server is, and refuses other web pages at that server's port.
//
// The console compiles the app, so the check is added at build time with go
// build's -overlay option: one line in net/http and one added file. The app's
// source does not change, so every app is covered, copies people have already
// shaped included. The check is active only in a process the console started,
// only on the port the console gave it.
package appguard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// KeyEnv hands the started server its key. The check removes it from the
	// environment before app code runs.
	KeyEnv = "BASHY_APP_KEY"
	// KeyHeader carries the key on a request the console forwards.
	KeyHeader = "X-Bashy-App-Key"

	refusedHeader = "X-Bashy-App-Guard"
	hook          = "func (sh serverHandler) ServeHTTP(rw ResponseWriter, req *Request) {\n"
	call          = "\tif !bashyAppGuard(rw, req) {\n\t\treturn\n\t}\n"
)

//go:embed guard.go.txt
var guard []byte

// ErrUnprotected is a server that answers a request made to a foreign name.
var ErrUnprotected = errors.New("the app's server answers requests from outside the console, so bashy does not serve it. Fix: listen on $ADDR with Go's net/http server (http.Server or http.ListenAndServe) in the app's server main")

// Binary is the cached server's file name. It changes with the check, so a
// binary built without it, or with an older one, is never reused.
func Binary() string {
	sum := sha256.Sum256(append(append([]byte(nil), guard...), hook+call...))
	return "server-" + hex.EncodeToString(sum[:4])
}

// Overlay writes the build overlay for the toolchain at goroot into dir and
// returns the file for go build -overlay.
func Overlay(goroot, dir string) (string, error) {
	server := filepath.Join(goroot, "src", "net", "http", "server.go")
	body, err := os.ReadFile(server)
	if err != nil {
		return "", fmt.Errorf("cannot protect the app's server: %w. Fix: run `bashy go version` to install bashy's Go toolchain again", err)
	}
	src := strings.ReplaceAll(string(body), "\r\n", "\n")
	if strings.Count(src, hook) != 1 {
		return "", fmt.Errorf("cannot protect the app's server: the Go toolchain at %s is not one this bashy knows. Fix: `bashy upgrade`, or build with the Go version `bashy go version` prints", goroot)
	}
	patched, added := filepath.Join(dir, "server.go"), filepath.Join(dir, "guard.go")
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {
		server: patched,
		filepath.Join(filepath.Dir(server), "zz_bashy_app_guard.go"): added,
	}})
	if err != nil {
		return "", err
	}
	file := filepath.Join(dir, "overlay.json")
	for name, data := range map[string][]byte{
		patched: []byte(strings.Replace(src, hook, hook+call, 1)), added: guard, file: overlay,
	} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			return "", err
		}
	}
	return file, nil
}

// Outside returns a path to the toolchain at goroot that is not below the
// module cache. An app's go.mod may select a toolchain go has downloaded there,
// and go refuses to overlay files of the module cache. The path is then a link
// in dir; unlink removes it and must run before dir is removed.
func Outside(goroot, modcache, dir string) (root string, unlink func(), err error) {
	rel, err := filepath.Rel(modcache, goroot)
	if modcache == "" || err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return goroot, func() {}, nil
	}
	link := filepath.Join(dir, "goroot")
	if err := os.Symlink(goroot, link); err != nil {
		if runtime.GOOS != "windows" {
			return "", nil, err
		}
		// A symlink needs a right most Windows accounts lack; a junction does not.
		if out, jerr := exec.Command("cmd", "/c", "mklink", "/J", link, goroot).CombinedOutput(); jerr != nil {
			return "", nil, fmt.Errorf("link the Go toolchain: %w: %s", jerr, out)
		}
	}
	return link, func() { _ = os.Remove(link) }, nil
}

// NewKey returns the key of one started server.
func NewKey() string { return rand.Text() }

// Probe asks the server at addr once under a foreign name and returns
// ErrUnprotected unless the check refused it.
func Probe(ctx context.Context, addr string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", nil)
	if err != nil {
		return err
	}
	req.Host = "other-name.invalid"
	tr := &http.Transport{DisableKeepAlives: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("%w (%v)", ErrUnprotected, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(refusedHeader) == "" {
		return ErrUnprotected
	}
	return nil
}
