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
