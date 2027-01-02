// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/coopauth"
)

func TestWayBackProxiedCSPPrefixAndMode(t *testing.T) {
	var upstreamHits int
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits++
		switch r.URL.Path {
		case "/strict":
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'none'")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Strict</title></head><body><h1>Strict</h1></body></html>`))
		case "/nonced":
			w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'nonce-abc123'")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Nonced</title></head><body><h1>Nonced</h1></body></html>`))
		case "/gzipped":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Encoding", "gzip")
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(`<!doctype html><html><head><title>Gzip</title></head><body><h1>Gzip</h1></body></html>`))
			_ = gz.Close()
			_, _ = w.Write(buf.Bytes())
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			fl := w.(http.Flusher)
			_, _ = w.Write([]byte("data: first\n\n"))
			fl.Flush()
			time.Sleep(50 * time.Millisecond)
			_, _ = w.Write([]byte("data: second\n\n"))
			fl.Flush()
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>Outpost</title></head><body><header><h1>outpost admin</h1></header></body></html>`))
		}
	}))
	t.Cleanup(up.Close)
	port := up.Listener.Addr().(*net.TCPAddr).Port

	lookPath := filepath.Join(t.TempDir(), "ui.json")
	panels := []Panel{
		{Name: "host", Label: "Host", Path: "/host/", Mode: atlas.WebProxy, ProxyHost: "127.0.0.1", Port: port, Available: true, Source: "builtin", Auth: AuthSystem},
		{Name: "today", Label: "Brief", Path: "/today/", Mode: atlas.WebProxy, ProxyHost: "127.0.0.1", Port: port, Available: true, Source: "registered", Auth: AuthSystem},
	}
	h := newTestHandler(t, Options{Panels: panels, LookStorePath: lookPath})
	htmlHdr := http.Header{"Accept": {"text/html,application/xhtml+xml"}}

	// 1. Plain same-tab proxied HTML gets #all-apps-btn pointing to "/" with no script tag.
	w := do(h, http.MethodGet, "/host/", "127.0.0.1:5555", htmlHdr)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /host/ = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `id="all-apps-btn"`) || !strings.Contains(body, `href="/"`) {
		t.Fatalf("GET /host/ missing way-back button: %s", body)
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		t.Fatalf("GET /host/ must not inject any script tag: %s", body)
	}

	// 2. Under a route prefix, deep subpaths still point back to the prefixed Apps root.
	prefHdr := http.Header{
		"Accept":                    {"text/html"},
		coopauth.HdrForwardedPrefix: {"/matrix/h/box/app/console"},
		coopauth.HdrRemoteUser:      {"owner@example.com"},
	}
	wp := do(h, http.MethodGet, "/host/sub/page", "127.0.0.1:5555", prefHdr)
	if wp.Code != http.StatusOK {
		t.Fatalf("prefixed GET /host/sub/page = %d (%s)", wp.Code, wp.Body.String())
	}
	if !strings.Contains(wp.Body.String(), `href="/matrix/h/box/app/console/"`) {
		t.Fatalf("prefixed GET /host/sub/page wrong href: %s", wp.Body.String())
	}

	// 3. Strict CSP ("default-src 'self'; script-src 'none'") is preserved untouched and
	//    uses a same-origin stylesheet link instead of inline <style>.
	ws := do(h, http.MethodGet, "/host/strict", "127.0.0.1:5555", htmlHdr)
	if got := ws.Header().Get("Content-Security-Policy"); got != "default-src 'self'; script-src 'none'" {
		t.Fatalf("CSP changed: %q", got)
	}
	sbody := ws.Body.String()
	if !strings.Contains(sbody, `id="all-apps-btn"`) {
		t.Fatalf("strict CSP page missing button: %s", sbody)
	}
	if strings.Contains(strings.ToLower(sbody), "<style") {
		t.Fatalf("strict CSP page must not inject inline <style>: %s", sbody)
	}
	if !strings.Contains(sbody, `<link rel="stylesheet" href="/_shape/wayback.css`) {
		t.Fatalf("strict CSP page missing same-origin wayback stylesheet link: %s", sbody)
	}
	// Verify the stylesheet route itself serves text/css.
	wcss := do(h, http.MethodGet, "/_shape/wayback.css", "127.0.0.1:5555", nil)
	if wcss.Code != http.StatusOK || !strings.Contains(wcss.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("GET /_shape/wayback.css = %d ct=%q", wcss.Code, wcss.Header().Get("Content-Type"))
	}

	// 4. Nonced style-src CSP gets a matching nonce on <style>.
	wn := do(h, http.MethodGet, "/host/nonced", "127.0.0.1:5555", htmlHdr)
	if got := wn.Header().Get("Content-Security-Policy"); got != "default-src 'none'; style-src 'nonce-abc123'" {
		t.Fatalf("nonced CSP changed: %q", got)
	}
	if !strings.Contains(wn.Body.String(), `<style nonce="abc123">`) {
		t.Fatalf("nonced CSP page did not reuse style nonce: %s", wn.Body.String())
	}

	// 5. Gzipped HTML response from upstream is still cleanly injected without broken encoding.
	wg := do(h, http.MethodGet, "/host/gzipped", "127.0.0.1:5555", htmlHdr)
	if wg.Code != http.StatusOK || !strings.Contains(wg.Body.String(), `id="all-apps-btn"`) || wg.Header().Get("Content-Encoding") != "" {
		t.Fatalf("gzipped HTML failed: code=%d enc=%q body=%q", wg.Code, wg.Header().Get("Content-Encoding"), wg.Body.String())
	}

	// 6. Live SSE connection streams without buffering or HTML injection.
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/host/sse", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE request: %v", err)
	}
	defer resp.Body.Close()
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE content-type = %q", resp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(resp.Body)
	var events []string
	for sc.Scan() {
		if line := sc.Text(); strings.HasPrefix(line, "data: ") {
			events = append(events, line)
		}
	}
	if strings.Join(events, "|") != "data: first|data: second" {
		t.Fatalf("SSE events = %v", events)
	}

	// 7. New-tab mode omits #all-apps-btn on proxied pages.
	if err := os.WriteFile(lookPath, []byte(`{"schema_version":"bashy-console-look-v1","open_apps":"new-tab"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wnt := do(h, http.MethodGet, "/host/", "127.0.0.1:5555", htmlHdr)
	if strings.Contains(wnt.Body.String(), `id="all-apps-btn"`) {
		t.Fatalf("new-tab mode must omit button on /host/")
	}

	// 8. Framed requests (Sec-Fetch-Dest: iframe) and /today/feed are untouched.
	if err := os.WriteFile(lookPath, []byte(`{"schema_version":"bashy-console-look-v1","open_apps":"same-tab"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ifHdr := http.Header{"Accept": {"text/html"}, "Sec-Fetch-Dest": {"iframe"}}
	wif := do(h, http.MethodGet, "/host/", "127.0.0.1:5555", ifHdr)
	if strings.Contains(wif.Body.String(), `id="all-apps-btn"`) {
		t.Fatalf("iframe request must not receive way-back button")
	}
	wfeed := do(h, http.MethodGet, "/today/feed", "127.0.0.1:5555", htmlHdr)
	if strings.Contains(wfeed.Body.String(), `id="all-apps-btn"`) {
		t.Fatalf("/today/feed must not receive way-back button")
	}

	if upstreamHits == 0 {
		t.Fatal("upstream never hit")
	}
}

func TestWayBackPreservesWebSocketUpgrade(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(w, "want websocket upgrade", http.StatusBadRequest)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijacker", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\nPONG")
		_ = rw.Flush()
	}))
	t.Cleanup(up.Close)
	port := up.Listener.Addr().(*net.TCPAddr).Port

	h := newTestHandler(t, Options{
		Panels: []Panel{{Name: "host", Label: "Host", Path: "/host/", Mode: atlas.WebProxy, ProxyHost: "127.0.0.1", Port: port, Available: true, Source: "builtin", Auth: AuthSystem}},
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	conn, err := net.DialTimeout("tcp", srv.Listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = conn.Write([]byte("GET /host/ws HTTP/1.1\r\nHost: " + srv.Listener.Addr().String() + "\r\nOrigin: " + srv.URL + "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nAccept: text/html\r\n\r\n"))
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("upgrade status = %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("upgrade headers: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	payload := make([]byte, 4)
	if _, err := br.Read(payload); err != nil || string(payload) != "PONG" {
		t.Fatalf("websocket payload = %q err=%v", string(payload), err)
	}
}

func TestWayBackUnicodeInsertionAndMixedCaseEndTags(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		prefix string
		suffix string
	}{
		{
			name:   "turkish dotted I before </body>",
			body:   "<html><body>İstanbul</body></html>",
			prefix: "<html><body>İstanbul",
			suffix: "</body></html>",
		},
		{
			name:   "turkish dotted I before mixed-case </BoDy>",
			body:   "<html><body>İstanbul</BoDy></html>",
			prefix: "<html><body>İstanbul",
			suffix: "</BoDy></html>",
		},
		{
			name:   "turkish dotted I before mixed-case </HtMl>",
			body:   "<html><p>İstanbul</HtMl>",
			prefix: "<html><p>İstanbul",
			suffix: "</HtMl>",
		},
		{
			name:   "turkish dotted I with mixed-case doctype and no closing tag",
			body:   "<!DoCtYpE HtMl><p>İstanbul</p>",
			prefix: "<!DoCtYpE HtMl><p>İstanbul</p>",
			suffix: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := withAllAppsButton(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}), "/viewer", func() string { return OpenSameTab })

			req := httptest.NewRequest(http.MethodGet, "/viewer/report.html", nil)
			req.Header.Set("Accept", "text/html")
			req.Header.Set("Sec-Fetch-Dest", "document")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			got := rec.Body.String()
			if !strings.HasPrefix(got, tc.prefix) {
				t.Fatalf("prefix mismatch:\n got: %q\nwant prefix: %q", got, tc.prefix)
			}
			if !strings.HasSuffix(got, tc.suffix) {
				t.Fatalf("suffix mismatch:\n got: %q\nwant suffix: %q", got, tc.suffix)
			}
			added := got[len(tc.prefix) : len(got)-len(tc.suffix)]
			if !strings.Contains(added, `id="all-apps-btn"`) {
				t.Fatalf("inserted markup missing #all-apps-btn: %q", added)
			}
		})
	}
}

func TestWayBackAttachmentDownloadPreservedByteForByte(t *testing.T) {
	const savedHTML = "<html><body>saved report</body></html>"

	for _, tc := range []struct {
		name        string
		openApps    string
		disposition string
		wantInject  bool
	}{
		{
			name:        "attachment same-tab passes through untouched",
			openApps:    OpenSameTab,
			disposition: "attachment; filename=report.html",
			wantInject:  false,
		},
		{
			name:        "uppercase attachment same-tab passes through untouched",
			openApps:    OpenSameTab,
			disposition: `ATTACHMENT; filename="report.html"`,
			wantInject:  false,
		},
		{
			name:        "attachment new-tab preserves download headers",
			openApps:    OpenNewTab,
			disposition: "attachment; filename=report.html",
			wantInject:  false,
		},
		{
			name:        "inline disposition still gets way-back link",
			openApps:    OpenSameTab,
			disposition: "inline; filename=report.html",
			wantInject:  true,
		},
		{
			name:        "ordinary inline page without disposition gets way-back link",
			openApps:    OpenSameTab,
			disposition: "",
			wantInject:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := withAllAppsButton(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				if tc.disposition != "" {
					w.Header().Set("Content-Disposition", tc.disposition)
				}
				w.Header().Set("ETag", `"report-v1"`)
				w.Header().Set("Cache-Control", "private, max-age=60")
				w.Header().Set("Content-Length", "38")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(savedHTML))
			}), "/viewer", func() string { return tc.openApps })

			req := httptest.NewRequest(http.MethodGet, "/viewer/report.html", nil)
			req.Header.Set("Accept", "text/html")
			req.Header.Set("Sec-Fetch-Dest", "document")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Fatalf("Content-Type = %q", got)
			}
			if got := rec.Header().Get("Content-Disposition"); got != tc.disposition {
				t.Fatalf("Content-Disposition = %q, want %q", got, tc.disposition)
			}

			if tc.wantInject {
				got := rec.Body.String()
				if !strings.Contains(got, `id="all-apps-btn"`) {
					t.Fatalf("inline page missing #all-apps-btn: %q", got)
				}
				return
			}

			if got := rec.Body.String(); got != savedHTML {
				t.Fatalf("attachment body modified: len=%d (want %d) body=%q", len(got), len(savedHTML), got)
			}
			if got := rec.Header().Get("Content-Length"); got != "38" {
				t.Fatalf("Content-Length = %q, want 38", got)
			}
			if got := rec.Header().Get("ETag"); got != `"report-v1"` {
				t.Fatalf("ETag = %q, want %q", got, `"report-v1"`)
			}
			if got := rec.Header().Get("Cache-Control"); got != "private, max-age=60" {
				t.Fatalf("Cache-Control = %q, want %q", got, "private, max-age=60")
			}
		})
	}
}
