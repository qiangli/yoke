// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/coopauth"
)

type webManifest struct {
	Name            string `json:"name"`
	ShortName       string `json:"short_name"`
	ID              string `json:"id"`
	StartURL        string `json:"start_url"`
	Scope           string `json:"scope"`
	Display         string `json:"display"`
	ThemeColor      string `json:"theme_color"`
	BackgroundColor string `json:"background_color"`
	Icons           []struct {
		Src, Sizes, Type, Purpose string
	} `json:"icons"`
}

// todayManifestAt fetches /today.webmanifest through the real
// todayFrameHandler (as coopauth.Mount would reach it), with the given
// already-mounted forwarded prefix — "/today" for loopback direct access,
// a longer one for a console reached behind a tunnel prefix.
func todayManifestAt(t *testing.T, mountedPrefix string) (webManifest, *httptest.ResponseRecorder) {
	t.Helper()
	_, s, _ := newTodayChatTestServer(t)
	h := s.todayFrameHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	r := httptest.NewRequest("GET", "/today.webmanifest", nil)
	if mountedPrefix != "" {
		r.Header.Set(coopauth.HdrForwardedPrefix, mountedPrefix)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var m webManifest
	if w.Code == http.StatusOK {
		_ = json.Unmarshal(w.Body.Bytes(), &m)
	}
	return m, w
}

// The computer's own place serves one manifest: installable, scoped to
// itself — never the console origin — with no secret of any kind inside it.
func TestTodayManifestServed(t *testing.T) {
	m, w := todayManifestAt(t, "/today")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today.webmanifest: %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	raw := w.Body.String()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	var icons []map[string]json.RawMessage
	if err := json.Unmarshal(fields["icons"], &icons); err != nil || len(icons) == 0 {
		t.Fatalf("icons: %v", err)
	}
	for _, icon := range icons {
		for _, name := range []string{"src", "sizes", "type", "purpose"} {
			if _, ok := icon[name]; !ok {
				t.Errorf("missing exact icon field %q in %s", name, raw)
			}
			if _, ok := icon[strings.ToUpper(name[:1])+name[1:]]; ok {
				t.Errorf("capitalized icon field %q in %s", name, raw)
			}
		}
	}
	for _, secret := range []string{"token", "ticket", "secret", "account", "session", "cookie", "password"} {
		if strings.Contains(strings.ToLower(raw), secret) {
			t.Fatalf("manifest names %q", secret)
		}
	}
	if m.Name != "Bashy" || m.ShortName != "Bashy" {
		t.Errorf("installed app = %q / %q", m.Name, m.ShortName)
	}
	if m.Display != "standalone" {
		t.Fatalf("display = %q, want standalone (its own window)", m.Display)
	}
	if m.Scope != "/today/" || m.StartURL != "/today/" {
		t.Fatalf("scope/start_url = %q/%q, want Today's own path, never the console origin", m.Scope, m.StartURL)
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

// Behind a tunnel prefix the manifest still names exactly Today's own path —
// the console's wider prefix widened by nothing — so an install never opens
// Sprint, Team or the launcher that share the same origin.
func TestTodayManifestScopedBehindPrefix(t *testing.T) {
	m, w := todayManifestAt(t, "/matrix/h/laptop/app/console/today")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today.webmanifest: %d", w.Code)
	}
	const want = "/matrix/h/laptop/app/console/today/"
	if m.Scope != want || m.StartURL != want || m.ID != want {
		t.Fatalf("scope/start_url/id = %q/%q/%q, want %q", m.Scope, m.StartURL, m.ID, want)
	}
}

// The direct page links the same manifest path and registers the same
// narrowed worker the relayed page does — A-189's "both" is pinned on this
// side too, not just the relay (Zephyr round-2 non-blocking note). The link
// also carries crossorigin="use-credentials" (Rilke round-2, point 1):
// without it a signed-in-only place answers the manifest fetch with the
// sign-in page, and nothing installs.
func TestTodayDirectManifestLinkAndServiceWorkerRegistered(t *testing.T) {
	_, s, _ := newTodayChatTestServer(t)
	h := s.todayFrameHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	r := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("GET / (direct Today page): %d", w.Code)
	}
	page := w.Body.String()
	if !strings.Contains(page, `<link rel="manifest" href="today/today.webmanifest" crossorigin="use-credentials">`) {
		t.Fatal("direct page missing the manifest link, or missing crossorigin=\"use-credentials\" (without it the manifest fetch omits cookies, a signed-in-only place answers with the sign-in page, and nothing installs)")
	}
	if !strings.Contains(page, `navigator.serviceWorker.register("today-sw.js", {scope: location.pathname})`) {
		t.Fatal("direct page does not register today-sw.js scoped to its own path")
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

// Both the direct page and the relayed one link the same manifest, with the
// same crossorigin="use-credentials", and theme colour; the relay keeps the
// house identity (A-83/A-187 together).
func TestTodayRelayedManifestLink(t *testing.T) {
	page := todayMarkPage(t, true)
	if !strings.Contains(page, `<link rel="manifest" href="today.webmanifest" crossorigin="use-credentials">`) || !strings.Contains(page, `<meta name="theme-color" content="#6141e8">`) {
		t.Fatal("relayed page missing the manifest link, its crossorigin=\"use-credentials\" (see TestTodayDirectManifestLinkAndServiceWorkerRegistered), or the theme colour")
	}
}

// The relayed manifest itself (not just the link to it) names the relay's
// own forwarded place, never a bare "/" that would also cover whatever else
// shares that origin.
func TestTodayRelayedManifestScoped(t *testing.T) {
	r := httptest.NewRequest("GET", "/today.webmanifest", nil)
	r.Header.Set(coopauth.HdrForwardedPrefix, "/matrix/h/demo/app/apps/today")
	w := httptest.NewRecorder()
	serveRelayedToday(w, r, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) }))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today.webmanifest (relayed): %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("Content-Type = %q", ct)
	}
	var m webManifest
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("manifest is not valid JSON: %v", err)
	}
	const want = "/matrix/h/demo/app/apps/today/"
	if m.Scope != want || m.StartURL != want {
		t.Fatalf("scope/start_url = %q/%q, want %q", m.Scope, m.StartURL, want)
	}
}

// The relayed page registers the same offline worker the direct page does,
// scoped to its own true path (location.pathname), never "./" or "/" —
// so an app installed from the relay also gets the offline fallback A-189
// promises, and never one that could control Sprint, Team or the launcher.
func TestTodayRelayedServiceWorkerRegistered(t *testing.T) {
	page := todayMarkPage(t, true)
	if !strings.Contains(page, `navigator.serviceWorker.register("today-sw.js", {scope: location.pathname})`) {
		t.Fatal("relayed page does not register today-sw.js scoped to its own path")
	}
}
