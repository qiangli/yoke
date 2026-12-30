// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"
)

type webManifest struct {
	Name            string `json:"name"`
	ShortName       string `json:"short_name"`
	StartURL        string `json:"start_url"`
	Scope           string `json:"scope"`
	Display         string `json:"display"`
	ThemeColor      string `json:"theme_color"`
	BackgroundColor string `json:"background_color"`
	Icons           []struct {
		Src, Sizes, Type, Purpose string
	} `json:"icons"`
}

// The computer's own place serves one manifest: installable, scoped to
// itself, with no secret of any kind inside it.
func TestTodayManifestServed(t *testing.T) {
	h := newTestHandler(t, Options{})
	w := do(h, "GET", "/today.webmanifest", "127.0.0.1:1234", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today.webmanifest: %d", w.Code)
	}
	raw := w.Body.Bytes()
	for _, secret := range []string{"token", "ticket", "secret", "account", "session", "cookie", "password"} {
		if strings.Contains(strings.ToLower(string(raw)), secret) {
			t.Fatalf("manifest names %q", secret)
		}
	}
	var m webManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	if m.Display != "standalone" {
		t.Fatalf("display = %q, want standalone (its own window)", m.Display)
	}
	if m.StartURL == "" || m.Scope == "" || !strings.HasPrefix(m.StartURL, m.Scope) {
		t.Fatalf("start_url %q must stay inside scope %q", m.StartURL, m.Scope)
	}
	if m.Scope == "" || strings.Contains(m.Scope, "://") {
		t.Fatalf("scope %q must stay relative to our own path", m.Scope)
	}
	var has192, has512, hasMaskable bool
	for _, icon := range m.Icons {
		switch {
		case icon.Sizes == "192x192" && icon.Purpose != "maskable":
			has192 = true
		case icon.Sizes == "512x512" && icon.Purpose == "maskable":
			hasMaskable = true
		case icon.Sizes == "512x512":
			has512 = true
		}
	}
	if !has192 || !has512 || !hasMaskable {
		t.Fatalf("icons missing a required size/purpose: %+v", m.Icons)
	}
}

// Every icon the manifest lists is actually served, at the size it claims.
func TestTodayManifestIconsServed(t *testing.T) {
	h := newTestHandler(t, Options{})
	for _, tc := range []struct {
		path string
		size int
	}{
		{"/assets/today-house-192.png", 192},
		{"/assets/today-house-512.png", 512},
		{"/assets/today-house-512-maskable.png", 512},
	} {
		w := do(h, "GET", tc.path, "127.0.0.1:1234", nil)
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("%s: %d %s", tc.path, w.Code, w.Header().Get("Content-Type"))
		}
		img, err := png.Decode(w.Body)
		if err != nil {
			t.Fatalf("%s: %v", tc.path, err)
		}
		if img.Bounds() != image.Rect(0, 0, tc.size, tc.size) {
			t.Fatalf("%s: wrong size %v", tc.path, img.Bounds())
		}
	}
}

// The plain unreachable page and the offline worker that serves it exist,
// say what to do, and never mention page data.
func TestTodayOfflinePageServed(t *testing.T) {
	h := newTestHandler(t, Options{})
	w := do(h, "GET", "/offline.html", "127.0.0.1:1234", nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Try again") {
		t.Fatalf("offline.html: %d %q", w.Code, w.Body.String())
	}
	w = do(h, "GET", "/today-sw.js", "127.0.0.1:1234", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("today-sw.js: %d", w.Code)
	}
	src := w.Body.String()
	if !strings.Contains(src, "offline.html") {
		t.Fatal("worker does not reference the offline page")
	}
	// The worker must be structurally unable to keep page data or a
	// signed-in answer: it never touches an API path or the session cookie,
	// and it only ever caches what it precached at install.
	for _, forbidden := range []string{"/api", "cookie", "session", "caches.put", "cache.put"} {
		if strings.Contains(src, forbidden) {
			t.Fatalf("worker references %q", forbidden)
		}
	}
}

// Both the direct page and the relayed one link the same manifest and
// theme colour; the relay keeps the house identity (A-83/A-172 together).
func TestTodayRelayedManifestLink(t *testing.T) {
	page := todayMarkPage(t, true)
	if !strings.Contains(page, `<link rel="manifest" href="today.webmanifest">`) || !strings.Contains(page, `<meta name="theme-color" content="#6141e8">`) {
		t.Fatal("relayed page missing the manifest link or theme colour")
	}
}
