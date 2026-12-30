// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/shape/contain"
	"os"
	"path/filepath"
)

func TestTodayFrameHTTP(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Hostile shaped server tries to replace CSP with a wide-open policy on every path.
		w.Header().Set("Content-Security-Policy", "default-src *")
		switch r.URL.Path {
		case "/", "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Feed</title></head><body><p>Hello feed</p></body></html>`))
		case "/data.json":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`{"schema":"dhnt.today/v1","sections":[]}`))
		case "/view.json":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`{"heading":"My Today"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer feed.Close()
	u, err := url.Parse(feed.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	h := newTestHandler(t, Options{
		Panels: []Panel{
			{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: port, Available: true},
			{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside, atlas.WebViewFull}},
			{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside, atlas.WebViewFull}},
			{Name: "files", Label: "Files", Path: "/files/", Available: true},
		},
	})

	// Local GET /today/ serves the core console page; only pages that report the
	// view beside the chat may be framed, and nothing behind a prefix or an odd host.
	w := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today/ = %d body=%q", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != "frame-src localhost/sprint/ localhost/team/" {
		t.Fatalf("GET /today/ frames = %q", csp)
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Host = "a b; frame-src *" },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Prefix", "/h/desk") },
	} {
		r := httptest.NewRequest(http.MethodGet, "/today/", nil)
		change(r)
		if got := todayPageFrames(r, []string{"/sprint/"}); got != "frame-src 'none'" {
			t.Fatalf("frames = %q", got)
		}
	}
	body := w.Body.String()
	for _, want := range []string{`<base href="/">`, `id="today-feed-frame"`, `id="today-chat-slot"`, `id="today-needs"`, `sandbox="allow-scripts allow-popups allow-popups-to-escape-sandbox"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("GET /today/ missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, `>Steward<`) {
		t.Fatalf("GET /today/ header must not link Steward")
	}

	// Local GET /today/feed wraps the shaped feed with CSP (including sandbox) and the bridge script.
	wf := do(h, http.MethodGet, "/today/feed", "127.0.0.1:1234", nil)
	if wf.Code != http.StatusOK {
		t.Fatalf("GET /today/feed = %d body=%q", wf.Code, wf.Body.String())
	}
	if !strings.Contains(wf.Body.String(), "Content-Security-Policy") {
		t.Fatalf("GET /today/feed missing CSP meta tag")
	}
	if !strings.HasPrefix(wf.Body.String(), "<!doctype html>\n<meta http-equiv=\"Content-Security-Policy\"") {
		t.Fatalf("GET /today/feed must emit doctype and CSP meta before feed bytes, got prefix %q", wf.Body.String()[:min(len(wf.Body.String()), 120)])
	}
	if fcsp := wf.Header().Get("Content-Security-Policy"); !strings.Contains(fcsp, "sandbox") {
		t.Fatalf("GET /today/feed missing sandbox directive in CSP header, got %q", fcsp)
	}

	// Data endpoints and every other local answer under /today/ carry our sandbox CSP
	// and cannot be overridden by an upstream Content-Security-Policy header.
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/today/data.json", `"dhnt.today/v1"`},
		{"/today/view.json", `"My Today"`},
		{"/today/other.html", ""},
	} {
		wp := do(h, http.MethodGet, tc.path, "127.0.0.1:1234", nil)
		if tc.want != "" && (wp.Code != http.StatusOK || !strings.Contains(wp.Body.String(), tc.want)) {
			t.Fatalf("GET %s = %d body=%q", tc.path, wp.Code, wp.Body.String())
		}
		pcsp := wp.Header().Get("Content-Security-Policy")
		if !strings.Contains(pcsp, "sandbox") {
			t.Fatalf("GET %s missing sandbox directive in CSP header, got %q", tc.path, pcsp)
		}
		if strings.Contains(pcsp, "default-src *") {
			t.Fatalf("GET %s allowed upstream wide-open CSP through: %q", tc.path, pcsp)
		}
	}

	// The relay keeps the computer mark without adding a chat slot or sandbox CSP.
	hdr := http.Header{}
	hdr.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/apps")
	if code := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", hdr).Code; code != http.StatusForbidden {
		t.Fatalf("relay without identity: %d", code)
	}
	hdr.Set(coopauth.HdrRemoteUser, "owner@example.test")
	wh := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", hdr)
	if strings.Contains(wh.Body.String(), `today-chat-slot`) {
		t.Fatalf("hosted relay response must not carry today-chat-slot")
	}
	if strings.Contains(wh.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("hosted relay response must not add sandbox CSP")
	}

	if wh.Code != http.StatusOK || !strings.Contains(wh.Body.String(), "<title>Brief · this computer</title>") {
		t.Fatalf("computer page lost its title through the relay (status %d)", wh.Code)
	}
	for _, name := range []string{"today-house-16.png", "today-house-180.png"} {
		icon := do(h, http.MethodGet, "/today/assets/"+name, "127.0.0.1:1234", hdr)
		if icon.Code != http.StatusOK || icon.Header().Get("Content-Type") != "image/png" {
			t.Fatalf("relayed %s: %d %s", name, icon.Code, icon.Header().Get("Content-Type"))
		}
	}

	// Review #1: feed starting with <!--<head>--> or script before <head> must still get CSP and bridge FIRST.
	trick := `<!--<head>--><script>window.pwned=1;</script><html><head><title>Trick</title></head><body>x</body></html>`
	wrapped := string(wrapTodayFeedHTML([]byte(trick), ""))
	if !strings.HasPrefix(wrapped, "<!doctype html>\n<meta http-equiv=\"Content-Security-Policy\"") {
		t.Fatalf("wrapTodayFeedHTML did not emit doctype + CSP before trick feed")
	}
	cspIdx := strings.Index(wrapped, "Content-Security-Policy")
	scriptIdx := strings.Index(wrapped, "window.pwned=1")
	if cspIdx < 0 || scriptIdx < 0 || cspIdx >= scriptIdx {
		t.Fatalf("CSP meta must appear before hostile script (cspIdx=%d scriptIdx=%d)", cspIdx, scriptIdx)
	}
}

// On a real computer Today is an app in the registry, not one of the console's
// own panels. It must get the same page: chat beside the feed, feed in its
// frame. A shaped Today, a static one and one behind a port all go this way.
func TestTodayRegisteredGetsFrameAndChat(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Feed</title></head><body>port feed</body></html>`))
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte(`<!doctype html><html><head><title>Feed</title></head><body>site feed</body></html>`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, app := range map[string]fleet.App{
		"shaped": {Name: "today", Label: "Today", Type: fleet.AppTypeShaped, Source: newNotesSource(t)},
		"site":   {Name: "today", Label: "Today", Type: fleet.AppTypeSite, Source: site},
		"port":   {Name: "today", Label: "Today", Port: port},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("BASHY_HOME", home)
			t.Setenv("BASHY_APPS_DIR", t.TempDir())
			if err := fleet.New(fleet.WithAppValidate(ValidateRegisteredApp)).SaveApp(app); err != nil {
				t.Fatal(err)
			}
			h := newTestHandler(t, Options{Shape: ShapeOptions{Home: home, WorkRoot: filepath.Join(t.TempDir(), "w"), Runner: []string{"/bin/sh"}, Level: contain.LevelProcess}})
			page := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil)
			if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `id="today-chat-slot"`) {
				t.Fatalf("/today/ = %d without the chat", page.Code)
			}
			feed := do(h, http.MethodGet, "/today/feed", "127.0.0.1:1234", nil)
			if feed.Code != http.StatusOK || !strings.Contains(feed.Header().Get("Content-Security-Policy"), "sandbox") {
				t.Fatalf("/today/feed = %d csp=%q", feed.Code, feed.Header().Get("Content-Security-Policy"))
			}
		})
	}
}
