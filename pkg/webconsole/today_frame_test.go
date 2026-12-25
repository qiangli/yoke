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
)

func TestTodayFrameHTTP(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Feed</title></head><body><p>Hello feed</p></body></html>`))
		case "/data.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"schema":"dhnt.today/v1","sections":[]}`))
		case "/view.json":
			w.Header().Set("Content-Type", "application/json")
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
		},
	})

	// Local GET /today/ serves the core console page with frame-src 'none'.
	w := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /today/ = %d body=%q", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src 'none'") {
		t.Fatalf("GET /today/ missing frame-src 'none' in CSP header, got %q", csp)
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

	// Other passed-through answers under /today/ (except data.json/view.json and relay) also carry sandbox CSP.
	wo := do(h, http.MethodGet, "/today/other.html", "127.0.0.1:1234", nil)
	if ocsp := wo.Header().Get("Content-Security-Policy"); !strings.Contains(ocsp, "sandbox") {
		t.Fatalf("GET /today/other.html missing sandbox directive in CSP header, got %q", ocsp)
	}

	// Data endpoints pass through unchanged.
	wd := do(h, http.MethodGet, "/today/data.json", "127.0.0.1:1234", nil)
	if wd.Code != http.StatusOK || !strings.Contains(wd.Body.String(), `"dhnt.today/v1"`) {
		t.Fatalf("GET /today/data.json = %d body=%q", wd.Code, wd.Body.String())
	}
	if strings.Contains(wd.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("GET /today/data.json should stay as-is without sandbox CSP")
	}
	wv := do(h, http.MethodGet, "/today/view.json", "127.0.0.1:1234", nil)
	if wv.Code != http.StatusOK || !strings.Contains(wv.Body.String(), `"My Today"`) {
		t.Fatalf("GET /today/view.json = %d body=%q", wv.Code, wv.Body.String())
	}
	if strings.Contains(wv.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("GET /today/view.json should stay as-is without sandbox CSP")
	}

	// Hosted relay request passes straight through (no chat slot, no sandbox CSP).
	hdr := http.Header{}
	hdr.Set(coopauth.HdrForwardedPrefix, "/matrix/h/host/app/today")
	wh := do(h, http.MethodGet, "/today/", "127.0.0.1:1234", hdr)
	if strings.Contains(wh.Body.String(), `today-chat-slot`) {
		t.Fatalf("hosted relay response must not carry today-chat-slot")
	}
	if strings.Contains(wh.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("hosted relay response must not add sandbox CSP")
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
