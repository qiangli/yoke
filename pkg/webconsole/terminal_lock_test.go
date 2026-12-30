// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/websession"
	"github.com/qiangli/yoke/pkg/webterm"
)

// cloudHeader is the tunnel shape: arrives over loopback with a vouched
// identity and a published base path. The value of the prefix must not
// matter, so tests use two different base paths.
func cloudTerminalHeader(prefix string) http.Header {
	return http.Header{
		coopauth.HdrForwardedPrefix: {prefix},
		coopauth.HdrRemoteUser:      {"owner@example.com"},
		coopauth.HdrRemoteGroups:    {"user"},
	}
}

func putCloudTerminal(t *testing.T, h http.Handler, peer string, hdr http.Header, enabled bool) *httptest.ResponseRecorder {
	t.Helper()
	v := "false"
	if enabled {
		v = "true"
	}
	r := httptest.NewRequest("PUT", "/api/look", strings.NewReader(`{"cloud_terminal":`+v+`}`))
	r.RemoteAddr = peer
	if strings.HasPrefix(peer, "127.") {
		r.Host = "localhost"
	}
	for k, vs := range hdr {
		for _, x := range vs {
			r.Header.Add(k, x)
		}
	}
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestTerminalLockRefusesCloud(t *testing.T) {
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
	})
	addrs := []string{"/term", "/term/", "/term/ws", "/shell"}
	prefixes := []string{"/matrix/h/laptop/app/console", "/app/otherapp"}
	for _, addr := range addrs {
		for _, prefix := range prefixes {
			t.Run(addr+" json "+prefix, func(t *testing.T) {
				w := do(h, "GET", addr, "127.0.0.1:5555", cloudTerminalHeader(prefix))
				if w.Code != http.StatusForbidden {
					t.Fatalf("code = %d, want 403 (body %q)", w.Code, w.Body.String())
				}
				if !strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
					t.Fatalf("body = %q, want the sentence", w.Body.String())
				}
				if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
					t.Fatalf("content-type = %q, want JSON", ct)
				}
				if loc := w.Header().Get("Location"); loc != "" {
					t.Fatalf("location = %q, want no redirect", loc)
				}
				if strings.Contains(w.Body.String(), "term.js") {
					t.Fatalf("terminal page was served: %q", w.Body.String())
				}
			})
			t.Run(addr+" page "+prefix, func(t *testing.T) {
				hdr := cloudTerminalHeader(prefix)
				hdr.Set("Accept", "text/html")
				w := do(h, "GET", addr, "127.0.0.1:5555", hdr)
				if w.Code != http.StatusForbidden {
					t.Fatalf("code = %d, want 403 (body %q)", w.Code, w.Body.String())
				}
				if !strings.Contains(w.Body.String(), terminalNotSupportedMessage) || !strings.Contains(w.Body.String(), "<h1>Terminal not supported</h1>") {
					t.Fatalf("body = %q, want the page sentence", w.Body.String())
				}
				if ct := w.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
					t.Fatalf("content-type = %q, want HTML", ct)
				}
			})
		}
		// A WebSocket upgrade always gets JSON, even with a browser Accept.
		hdr := cloudTerminalHeader(prefixes[0])
		hdr.Set("Accept", "text/html")
		hdr.Set("Upgrade", "websocket")
		hdr.Set("Connection", "Upgrade")
		w := do(h, "GET", addr, "127.0.0.1:5555", hdr)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Header().Get("Content-Type"), "application/json") || !strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
			t.Fatalf("%s ws = %d %q %q, want 403 JSON sentence", addr, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
	}
}

func TestTerminalLockAllowsLocal(t *testing.T) {
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
	})
	for _, addr := range []string{"/term", "/term/", "/shell"} {
		w := do(h, "GET", addr, "127.0.0.1:5555", nil)
		if strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
			t.Fatalf("%s: local got the lock sentence: %q", addr, w.Body.String())
		}
		if addr == "/term/" && w.Code != http.StatusOK {
			t.Fatalf("/term/ local = %d (body %q)", w.Code, w.Body.String())
		}
		if (addr == "/term" || addr == "/shell") && (w.Code != http.StatusFound || w.Header().Get("Location") != "/term/") {
			t.Fatalf("%s local = %d %q, want 302 /term/", addr, w.Code, w.Header().Get("Location"))
		}
	}
	// The socket without an upgrade is not the sentence either (bad handshake).
	w := do(h, "GET", "/term/ws", "127.0.0.1:5555", nil)
	if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("local /term/ws got the lock sentence: %q", w.Body.String())
	}
}

func TestTerminalLockSettingOnAndOff(t *testing.T) {
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
	})
	if w := do(h, "GET", "/term/", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console")); w.Code != http.StatusForbidden {
		t.Fatalf("default cloud /term/ = %d, want 403", w.Code)
	}
	if w := putCloudTerminal(t, h, "127.0.0.1:5555", nil, true); w.Code != http.StatusOK {
		t.Fatalf("owner PUT true = %d, want 200 (body %q)", w.Code, w.Body.String())
	}
	var view map[string]any
	if err := json.Unmarshal(putCloudTerminal(t, h, "127.0.0.1:5555", nil, true).Body.Bytes(), &view); err != nil {
		t.Fatalf("decode put true: %v", err)
	}
	// The read is per-open: the flag was re-read, not only the first request.
	if got := do(h, "GET", "/api/look", "127.0.0.1:5555", nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"cloud_terminal":true`) {
		t.Fatalf("GET /api/look = %d %q, want cloud_terminal true", got.Code, got.Body.String())
	}
	for _, addr := range []string{"/term/", "/term", "/shell"} {
		w := do(h, "GET", addr, "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console"))
		if strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
			t.Fatalf("%s with setting on got the sentence: %q", addr, w.Body.String())
		}
		if addr == "/term/" && w.Code != http.StatusOK {
			t.Fatalf("/term/ with setting on = %d (body %q)", w.Code, w.Body.String())
		}
	}
	if w := do(h, "GET", "/term/ws", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console")); w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("ws with setting on got the sentence: %q", w.Body.String())
	}
	if w := putCloudTerminal(t, h, "127.0.0.1:5555", nil, false); w.Code != http.StatusOK {
		t.Fatalf("owner PUT false = %d, want 200", w.Code)
	}
	if w := do(h, "GET", "/term/", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console")); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("cloud after off = %d %q, want 403 sentence", w.Code, w.Body.String())
	}
}

func TestTerminalLockVisitorCannotSet(t *testing.T) {
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
	})
	if w := putCloudTerminal(t, h, "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console"), true); w.Code != http.StatusForbidden {
		t.Fatalf("visitor PUT = %d, want 403 (body %q)", w.Code, w.Body.String())
	}
	if got := do(h, "GET", "/api/look", "127.0.0.1:5555", nil); !strings.Contains(got.Body.String(), `"cloud_terminal":false`) {
		t.Fatalf("visitor changed the flag: %q", got.Body.String())
	}
	if w := do(h, "GET", "/term/", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console")); w.Code != http.StatusForbidden {
		t.Fatalf("cloud after visitor PUT = %d, want 403", w.Code)
	}
}

func TestTerminalLockForgedHeaderFromHomeNetwork(t *testing.T) {
	sessions := websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
		RequireLogin:  true,
		Sessions:      sessions,
	})
	cookie, err := sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	auth := withCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
	forged := http.Header{
		coopauth.HdrForwardedPrefix: {"/matrix/h/laptop/app/console"},
		coopauth.HdrRemoteUser:      {"owner@example.com"},
	}
	// With the owner session the forged prefix is stripped and the home
	// network works exactly as before (not locked).
	forgedAuth := http.Header{
		coopauth.HdrForwardedPrefix: {"/matrix/h/laptop/app/console"},
		coopauth.HdrRemoteUser:      {"owner@example.com"},
		"Cookie":                    {auth.Get("Cookie")},
	}
	w := do(h, "GET", "/term/", "192.168.1.44:5555", forgedAuth)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("home forged+session = %d %q, want 200 without the sentence", w.Code, w.Body.String())
	}
	// Without a session the gate refuses, but with its own sentence — the
	// forged header neither locks nor vouches.
	w = do(h, "GET", "/term/", "192.168.1.44:5555", forged)
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("home forged = %d %q, want gate 403 without the lock sentence", w.Code, w.Body.String())
	}
	// The home owner can still turn the lock on from the home network.
	if w := putCloudTerminal(t, h, "192.168.1.44:5555", forgedAuth, true); w.Code != http.StatusOK {
		t.Fatalf("home owner PUT = %d (body %q), want 200", w.Code, w.Body.String())
	}
	if w := do(h, "GET", "/term/", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console")); w.Code != http.StatusOK {
		t.Fatalf("cloud after home PUT = %d, want 200", w.Code)
	}
}

func TestTerminalLockLeavesTodayViewerAlone(t *testing.T) {
	h := newTestHandler(t, Options{
		LookStorePath: filepath.Join(t.TempDir(), "ui.json"),
		Terminal:      webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}},
	})
	w := do(h, "GET", "/api/today/terminal?key=x", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console"))
	if w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("today viewer from cloud = %d %q, want its own 403 (local-only viewer refuses first)", w.Code, w.Body.String())
	}
	// Desktop is not the local shell: an invalid peer is 404, never the lock.
	w = do(h, "GET", "/desktop/not-a-peer", "127.0.0.1:5555", cloudTerminalHeader("/matrix/h/laptop/app/console"))
	if w.Code == http.StatusForbidden && strings.Contains(w.Body.String(), terminalNotSupportedMessage) {
		t.Fatalf("desktop from cloud got the lock sentence: %q", w.Body.String())
	}
}
