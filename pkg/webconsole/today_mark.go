// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
	"golang.org/x/net/html"
)

// The relay serves the computer's own page without the console's chat shell.
// Decorate that document alone. Leave feeds, scripts and other paths alone.
func serveRelayedToday(w http.ResponseWriter, r *http.Request, next http.Handler) {
	switch r.URL.Path {
	case "/today.webmanifest":
		// The forwarded prefix here already names this place's own relayed
		// path (e.g. .../apps/today) — the same value the relay used to
		// reach this handler at all, never widened.
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			writeTodayManifest(w, coopauth.BasePrefix(r)+"/", "assets/")
			return
		}
	case "/assets/today-house-16.png", "/assets/today-house-180.png", "/assets/today-house-192.png",
		"/assets/today-house-512.png", "/assets/today-house-512-maskable.png",
		"/today-sw.js", "/offline.html":
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && serveEmbeddedAsset(w, r, strings.TrimPrefix(r.URL.Path, "/")) {
			return
		}
	case "/", "/index.html":
		if r.Method == http.MethodGet {
			req := r.Clone(r.Context())
			req.Header.Set("Accept-Encoding", "identity")
			marked := &todayMarkWriter{ResponseWriter: w}
			next.ServeHTTP(marked, req)
			marked.finish()
			return
		}
	}
	next.ServeHTTP(w, r)
}

// Keep only the beginning of a document, even for a streaming response.
type todayMarkWriter struct {
	http.ResponseWriter
	started, mark bool
	prefix        []byte
}

func (m *todayMarkWriter) WriteHeader(code int) {
	if m.started {
		return
	}
	m.started = true
	h := m.Header()
	m.mark = code == http.StatusOK && strings.HasPrefix(h.Get("Content-Type"), "text/html") && h.Get("Content-Encoding") == ""
	if m.mark {
		h.Del("Content-Length")
		h.Del("ETag")
		h.Del("Last-Modified")
	}
	m.ResponseWriter.WriteHeader(code)
}

func (m *todayMarkWriter) Write(p []byte) (int, error) {
	if !m.started {
		if m.Header().Get("Content-Type") == "" {
			m.Header().Set("Content-Type", http.DetectContentType(p))
		}
		m.WriteHeader(http.StatusOK)
	}
	if !m.mark {
		return m.ResponseWriter.Write(p)
	}
	n := min(len(p), 64<<10-len(m.prefix))
	m.prefix = append(m.prefix, p[:n]...)
	if len(m.prefix) < 64<<10 {
		return n, nil
	}
	if err := m.finish(); err != nil {
		return n, err
	}
	written, err := m.ResponseWriter.Write(p[n:])
	return n + written, err
}

func (m *todayMarkWriter) finish() error {
	if !m.mark {
		return nil
	}
	m.mark = false
	_, err := m.ResponseWriter.Write(markTodayHeading(m.prefix))
	return err
}

// Preserve the shaped page's bytes outside the title and heading. A comment
// or a string in a script is not an insertion point.
func markTodayHeading(doc []byte) []byte {
	// The registration mirrors today.html's own: location.pathname is this
	// document's true external path whether the relay's own <base href> was
	// widened or not, so the worker never gets a scope wider than this place.
	//
	// crossorigin="use-credentials" on the manifest link: the HTML Standard
	// (§4.6.8.11 + §2.5.4) forces this fetch to the element's own CORS
	// settings, and without the attribute that is "same-origin" credentials
	// — which Chromium implements as cookies omitted even same-origin. On a
	// signed-in-only place like this one, that means the fetch answers with
	// the sign-in page instead of JSON, and nothing installs. Icon fetches
	// and the service worker's own script fetch are ordinary same-origin
	// requests (image and classic-worker-script fetches are credentialed by
	// default), so they need no equivalent attribute.
	const head = `<title>Today · this computer</title>
<link rel="icon" type="image/png" sizes="16x16" href="assets/today-house-16.png">
<link rel="apple-touch-icon" sizes="180x180" href="assets/today-house-180.png">
<link rel="manifest" href="today.webmanifest" crossorigin="use-credentials">
<meta name="theme-color" content="#6141e8">
<script>
if ("serviceWorker" in navigator) {
  navigator.serviceWorker.register("today-sw.js", {scope: location.pathname}).catch(() => {});
}
</script>`
	const badge = `<img src="assets/today-house-180.png" width="28" height="28" alt=""> `
	z := html.NewTokenizer(bytes.NewReader(doc))
	var out bytes.Buffer
	last, pos, titleStart := 0, 0, -1
	for {
		t := z.Next()
		if t == html.ErrorToken {
			break
		}
		start := pos
		pos += len(z.Raw())
		if t != html.StartTagToken && t != html.EndTagToken {
			continue
		}
		name, _ := z.TagName()
		switch {
		case t == html.StartTagToken && string(name) == "title" && last == 0:
			titleStart = start
		case t == html.EndTagToken && string(name) == "title" && titleStart >= 0:
			out.Write(doc[:titleStart])
			out.WriteString(head)
			last = pos
			titleStart = -1
		case t == html.EndTagToken && string(name) == "head" && last == 0:
			out.Write(doc[:start])
			out.WriteString(head)
			last = start
		case t == html.StartTagToken && string(name) == "h1":
			out.Write(doc[last:pos])
			out.WriteString(badge)
			out.Write(doc[pos:])
			return out.Bytes()
		}
	}
	out.Write(doc[last:])
	return out.Bytes()
}
