// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
)

const (
	// waybackAsset is the static stylesheet served under /_shape/wayback.css so
	// apps with strict CSP (for example default-src 'self' without
	// 'unsafe-inline') can still style the shared return button with zero CSP
	// violations and no policy changes.
	waybackAsset = "wayback.css"

	// waybackBodyLimit bounds buffered HTML page rewrites, matching
	// genieProxyBodyLimit; larger pages stream through untouched.
	waybackBodyLimit = 4 << 20
)

// waybackCSS styles the shared top-right "All apps" return button on mounted,
// proxied, shaped and static-site app pages, and reserves right padding on
// common top-level app headers so the button never overlaps an app's own
// header controls on desktop or phone widths. Pure CSS, no script.
const waybackCSS = `#all-apps-btn.apps-button{position:fixed;top:12px;right:12px;z-index:2147483647;box-sizing:border-box;width:36px;height:36px;margin:0;padding:0;display:inline-flex;align-items:center;justify-content:center;border-radius:8px;background:#ffffff;color:#0f172a;border:1px solid #cbd5e1;box-shadow:0 2px 8px rgba(0,0,0,0.16);text-decoration:none;line-height:1}` +
	`#all-apps-btn.apps-button:hover{background:#f8fafc;color:#2563eb;border-color:#94a3b8}` +
	`#all-apps-btn.apps-button svg{width:18px;height:18px;display:block;flex:none}` +
	`@media (prefers-color-scheme:dark){#all-apps-btn.apps-button{background:#1e293b;color:#f8fafc;border-color:#475569;box-shadow:0 2px 8px rgba(0,0,0,0.45)}#all-apps-btn.apps-button:hover{background:#334155;color:#60a5fa;border-color:#64748b}}` +
	`html.dark-mode #all-apps-btn.apps-button,html[data-theme="dark"] #all-apps-btn.apps-button{background:#1e293b;color:#f8fafc;border-color:#475569;box-shadow:0 2px 8px rgba(0,0,0,0.45)}` +
	`html[data-theme="light"] #all-apps-btn.apps-button{background:#ffffff;color:#0f172a;border-color:#cbd5e1;box-shadow:0 2px 8px rgba(0,0,0,0.16)}` +
	`body>header,#app>header,#root>header,#page-content>header,header.flexbar,header.app-header{box-sizing:border-box;padding-right:60px!important}` +
	`.bgn-corner.bgn-tr{right:56px!important}` +
	// genie's review bar spans the top; its last button must not sit under the way back.
	`.bgn-bar{padding-right:60px!important}`

// meetNewTabHideCSS hides Meet's SPA-drawn return button when the console is in
// new-tab mode so Meet obeys the same open_apps setting as every other app.
const meetNewTabHideCSS = `header.console-bar a[title="All apps"]{display:none!important}`

var waybackCSSETag = func() string {
	sum := sha256.Sum256([]byte(waybackCSS))
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}()

// serveWaybackCSS serves waybackCSS from memory at /_shape/wayback.css.
func serveWaybackCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("ETag", waybackCSSETag)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get("If-None-Match") == waybackCSSETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, waybackCSS)
	}
}

// waybackLauncherHref returns the console launcher URL for a request served
// under mount (for example "/host" or "/files"), preserving any route prefix.
func waybackLauncherHref(r *http.Request, mount string) string {
	if b, ok := r.Context().Value(launcherBaseKey{}).(string); ok && b != "" {
		return b
	}
	raw := strings.TrimRight(r.Header.Get(coopauth.HdrForwardedPrefix), "/")
	if raw == "" {
		return "/"
	}
	if mount != "" && strings.HasSuffix(raw, mount) {
		raw = strings.TrimSuffix(raw, mount)
	}
	if raw == "" {
		return "/"
	}
	return raw + "/"
}

// withAllAppsButton wraps a mounted panel handler so every full HTML page it
// serves in same-tab mode carries the console's shared top-right "All apps"
// return control. Non-HTML responses, SSE streams, WebSocket upgrades, framed
// subdocuments, and new-tab mode pass through untouched.
func withAllAppsButton(next http.Handler, mount string, openApps func() string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !waybackEligibleRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		newTab := openApps != nil && openApps() == OpenNewTab
		hideMeet := mount == "/meet" && newTab
		noInject := (mount == "/meet" && !newTab) || (mount != "/meet" && newTab)

		// Always disable conditional GET caching on browser HTML page loads so
		// switching open_apps between same-tab and new-tab takes effect at once.
		r2 := r.Clone(r.Context())
		r2.Header = r.Header.Clone()
		r2.Header.Del("If-None-Match")
		r2.Header.Del("If-Modified-Since")
		if noInject {
			next.ServeHTTP(&noStoreHTMLWriter{w: w}, r2)
			return
		}

		// Request identity encoding from upstream proxies on loopback so HTML
		// can be rewritten without decoding; non-HTML requests never reach here.
		r2.Header.Del("Accept-Encoding")

		rw := &waybackResponseWriter{w: w}
		next.ServeHTTP(rw, r2)
		if !rw.buffering {
			return
		}
		rw.finish(waybackLauncherHref(r, mount), hideMeet)
	})
}

func waybackEligibleRequest(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	if r.Header.Get("Upgrade") != "" || strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return false
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "text/event-stream") || !strings.Contains(accept, "text/html") {
		return false
	}
	if dest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest"))); dest != "" && dest != "document" {
		return false
	}
	return true
}

func isHTMLContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	return strings.HasPrefix(ct, "text/html")
}

func isAttachmentDisposition(values []string) bool {
	for _, v := range values {
		disp, _, _ := strings.Cut(v, ";")
		if strings.EqualFold(strings.TrimSpace(disp), "attachment") {
			return true
		}
	}
	return false
}

// waybackResponseWriter sniffs the response status and Content-Type on
// WriteHeader so only complete 200 text/html responses are buffered. Everything
// else (SSE, JSON, redirects, errors, binary downloads) streams straight
// through with zero buffering.
type waybackResponseWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
	buffering   bool
	passthrough bool
	status      int
	buf         bytes.Buffer
}

func (rw *waybackResponseWriter) Header() http.Header { return rw.w.Header() }

func (rw *waybackResponseWriter) Unwrap() http.ResponseWriter { return rw.w }

func (rw *waybackResponseWriter) WriteHeader(code int) {
	if rw.wroteHeader {
		return
	}
	rw.wroteHeader = true
	rw.status = code
	ct := rw.Header().Get("Content-Type")
	enc := strings.TrimSpace(rw.Header().Get("Content-Encoding"))
	encOK := enc == "" || strings.EqualFold(enc, "identity") || strings.EqualFold(enc, "gzip")
	if code == http.StatusOK && isHTMLContentType(ct) && encOK && !isAttachmentDisposition(rw.Header().Values("Content-Disposition")) {
		rw.buffering = true
		return
	}
	rw.passthrough = true
	rw.w.WriteHeader(code)
}

func (rw *waybackResponseWriter) Write(p []byte) (int, error) {
	if !rw.wroteHeader {
		if rw.Header().Get("Content-Type") == "" {
			rw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		rw.WriteHeader(http.StatusOK)
	}
	if rw.passthrough {
		return rw.w.Write(p)
	}
	if rw.buf.Len()+len(p) > waybackBodyLimit {
		rw.flushToPassthrough()
		return rw.w.Write(p)
	}
	return rw.buf.Write(p)
}

func (rw *waybackResponseWriter) flushToPassthrough() {
	rw.buffering = false
	rw.passthrough = true
	rw.w.WriteHeader(rw.status)
	if rw.buf.Len() > 0 {
		_, _ = rw.w.Write(rw.buf.Bytes())
		rw.buf.Reset()
	}
}

func (rw *waybackResponseWriter) Flush() {
	if rw.passthrough {
		if fl, ok := rw.w.(http.Flusher); ok {
			fl.Flush()
		}
	}
}

func (rw *waybackResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := rw.w.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("response writer does not support hijacking")
}

func (rw *waybackResponseWriter) finish(launcherHref string, hideMeet bool) {
	raw := rw.buf.Bytes()
	body := raw
	gunzipped := false
	if strings.EqualFold(strings.TrimSpace(rw.Header().Get("Content-Encoding")), "gzip") {
		decoded, ok := gunzipBounded(raw, waybackBodyLimit)
		if !ok {
			rw.w.WriteHeader(rw.status)
			_, _ = rw.w.Write(raw)
			return
		}
		body = decoded
		gunzipped = true
	}

	out, changed := injectMountedWayBack(body, rw.Header().Values("Content-Security-Policy"), launcherHref, hideMeet)
	if !changed {
		rw.w.WriteHeader(rw.status)
		_, _ = rw.w.Write(raw)
		return
	}
	if gunzipped {
		rw.Header().Del("Content-Encoding")
	}
	rw.Header().Del("ETag")
	rw.Header().Del("Last-Modified")
	rw.Header().Set("Cache-Control", "no-store")
	rw.Header().Set("Content-Length", strconv.Itoa(len(out)))
	rw.w.WriteHeader(rw.status)
	_, _ = rw.w.Write(out)
}

// noStoreHTMLWriter prevents browsers from caching a mounted panel's HTML
// across open_apps mode toggles while streaming every response unbuffered.
type noStoreHTMLWriter struct {
	w           http.ResponseWriter
	wroteHeader bool
}

func (nw *noStoreHTMLWriter) Header() http.Header { return nw.w.Header() }

func (nw *noStoreHTMLWriter) Unwrap() http.ResponseWriter { return nw.w }

func (nw *noStoreHTMLWriter) WriteHeader(code int) {
	if nw.wroteHeader {
		return
	}
	nw.wroteHeader = true
	if code == http.StatusOK && isHTMLContentType(nw.Header().Get("Content-Type")) && !isAttachmentDisposition(nw.Header().Values("Content-Disposition")) {
		nw.Header().Del("ETag")
		nw.Header().Del("Last-Modified")
		nw.Header().Set("Cache-Control", "no-store")
	}
	nw.w.WriteHeader(code)
}

func (nw *noStoreHTMLWriter) Write(p []byte) (int, error) {
	if !nw.wroteHeader {
		if nw.Header().Get("Content-Type") == "" {
			nw.Header().Set("Content-Type", http.DetectContentType(p))
		}
		nw.WriteHeader(http.StatusOK)
	}
	return nw.w.Write(p)
}

func (nw *noStoreHTMLWriter) Flush() {
	if fl, ok := nw.w.(http.Flusher); ok {
		fl.Flush()
	}
}

func (nw *noStoreHTMLWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := nw.w.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("response writer does not support hijacking")
}

func gunzipBounded(data []byte, limit int64) ([]byte, bool) {
	gr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	defer gr.Close()
	out, err := io.ReadAll(io.LimitReader(gr, limit+1))
	if err != nil || int64(len(out)) > limit {
		return nil, false
	}
	return out, true
}

func injectMountedWayBack(doc []byte, cspHeaders []string, launcherHref string, hideMeet bool) ([]byte, bool) {
	at := waybackInsertIndex(doc)
	if at < 0 {
		return doc, false
	}
	if hideMeet {
		if bytes.Contains(doc, []byte(meetNewTabHideCSS)) {
			return doc, false
		}
		snippet := waybackStyleTag(cspHeaders, launcherHref, meetNewTabHideCSS, false)
		return insertAt(doc, at, snippet), true
	}
	if bytes.Contains(doc, []byte(`id="all-apps-btn"`)) {
		return doc, false
	}
	snippet := waybackStyleTag(cspHeaders, launcherHref, waybackCSS, true) +
		allAppsButtonHTMLWith("apps-button", launcherHref)
	return insertAt(doc, at, snippet), true
}

func waybackInsertIndex(doc []byte) int {
	if at := lastIndexASCIIFold(doc, "</body>"); at >= 0 {
		return at
	}
	if at := lastIndexASCIIFold(doc, "</html>"); at >= 0 {
		return at
	}
	if containsASCIIFold(doc, "<!doctype html") || containsASCIIFold(doc, "<html") {
		return len(doc)
	}
	return -1
}

func matchASCIIFold(b []byte, lower string) bool {
	for i := 0; i < len(lower); i++ {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func lastIndexASCIIFold(b []byte, lower string) int {
	for i := len(b) - len(lower); i >= 0; i-- {
		if matchASCIIFold(b[i:], lower) {
			return i
		}
	}
	return -1
}

func containsASCIIFold(b []byte, lower string) bool {
	for i := 0; i <= len(b)-len(lower); i++ {
		if matchASCIIFold(b[i:], lower) {
			return true
		}
	}
	return false
}

func insertAt(doc []byte, at int, insert string) []byte {
	out := make([]byte, 0, len(doc)+len(insert))
	out = append(out, doc[:at]...)
	out = append(out, insert...)
	out = append(out, doc[at:]...)
	return out
}

// waybackStyleTag chooses a style delivery that respects every
// Content-Security-Policy header on the response without modifying the policy:
//   - Inline <style> when no CSP blocks inline styles (including opaque-origin
//     sandboxed sites).
//   - <style nonce="..."> when a CSP requires a style nonce.
//   - Same-origin <link rel="stylesheet" href=".../_shape/wayback.css"> when a
//     CSP forbids inline styles (such as default-src 'self').
func waybackStyleTag(cspHeaders []string, launcherHref, css string, allowExternal bool) string {
	inlineAllowed := true
	styleNonce := ""
	for _, hdr := range cspHeaders {
		for _, policy := range strings.Split(hdr, ",") {
			dir, found := effectiveStyleDirective(policy)
			if !found {
				continue
			}
			if n := cspNonce(dir); n != "" {
				inlineAllowed = false
				if styleNonce == "" {
					styleNonce = n
				}
				continue
			}
			if !cspAllowsUnsafeInline(dir) {
				inlineAllowed = false
			}
		}
	}
	if inlineAllowed {
		return "<style>" + css + "</style>"
	}
	if styleNonce != "" {
		return `<style nonce="` + html.EscapeString(styleNonce) + `">` + css + `</style>`
	}
	if allowExternal {
		href := launcherHref + genieMount + "/" + waybackAsset + "?v=" + strings.Trim(waybackCSSETag, `"`)
		return `<link rel="stylesheet" href="` + html.EscapeString(href) + `">`
	}
	return "<style>" + css + "</style>"
}

func effectiveStyleDirective(policy string) (string, bool) {
	var styleElem, styleSrc, defaultSrc string
	for _, part := range strings.Split(policy, ";") {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) == 0 {
			continue
		}
		name := strings.ToLower(fields[0])
		val := strings.Join(fields[1:], " ")
		switch name {
		case "style-src-elem":
			if styleElem == "" {
				styleElem = val
			}
		case "style-src":
			if styleSrc == "" {
				styleSrc = val
			}
		case "default-src":
			if defaultSrc == "" {
				defaultSrc = val
			}
		}
	}
	switch {
	case styleElem != "":
		return styleElem, true
	case styleSrc != "":
		return styleSrc, true
	case defaultSrc != "":
		return defaultSrc, true
	default:
		return "", false
	}
}

func cspNonce(directive string) string {
	for _, tok := range strings.Fields(directive) {
		low := strings.ToLower(tok)
		if strings.HasPrefix(low, "'nonce-") && strings.HasSuffix(tok, "'") && len(tok) > len("'nonce-'") {
			return tok[len("'nonce-") : len(tok)-1]
		}
	}
	return ""
}

func cspAllowsUnsafeInline(directive string) bool {
	hasUnsafe := false
	for _, tok := range strings.Fields(directive) {
		low := strings.ToLower(tok)
		if low == "'unsafe-inline'" {
			hasUnsafe = true
		}
		if strings.HasPrefix(low, "'nonce-") || strings.HasPrefix(low, "'sha256-") ||
			strings.HasPrefix(low, "'sha384-") || strings.HasPrefix(low, "'sha512-") {
			return false
		}
	}
	return hasUnsafe
}
