// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"html"
	"net/http"
	"strings"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// terminalNotSupportedMessage is the second-lock sentence, identical to the
// hosted service's TerminalNotSupportedMessage, shown as page and as JSON
// wherever the console refuses its standalone terminal to a hosted visit.
const terminalNotSupportedMessage = "The terminal is not supported on dhnt.io. Open it on your computer or on your home network."

// isTerminalPath reports whether p is one of the standalone terminal doors:
// /term, /term/, /term/ws (any /term/ subpath, dispatched inside) and /shell.
func isTerminalPath(p string) bool {
	if p == "/term" || p == "/shell" {
		return true
	}
	return strings.HasPrefix(p, "/term/")
}

// terminalPanelOn reports whether the standalone terminal panel is routed
// at all. A --disable terminal must fall through to the launcher, not the
// lock sentence.
func (s *server) terminalPanelOn() bool {
	if s == nil {
		return false
	}
	for _, p := range s.panels {
		if p.Name == "terminal" {
			return true
		}
	}
	return false
}

// terminalLocked reports whether the second lock refuses this request: it
// arrived through the hosted tunnel and the computer owner has not turned
// the cloud terminal back on. ArrivedViaCloud is header presence, so any
// published base path (any X-Forwarded-Prefix value) counts, not only the
// stock app name. On the computer and the home network nothing changes.
func (s *server) terminalLocked(r *http.Request) bool {
	return s.terminalPanelOn() && coopauth.ArrivedViaCloud(r) && !s.cloudTerminalEnabled()
}

// guardTerminal refuses a locked terminal request before anything starts
// (no page, no redirect, no PTY) and reports whether it did. It is the same
// sentence as the hosted gate, as a small page for a browser visit and as
// JSON for a program; a WebSocket upgrade always gets JSON.
func (s *server) guardTerminal(w http.ResponseWriter, r *http.Request) bool {
	if !s.terminalLocked(r) {
		return false
	}
	writeTerminalRefusal(w, r)
	return true
}

func writeTerminalRefusal(w http.ResponseWriter, r *http.Request) {
	if wantsHTMLResponse(r) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>Terminal not supported</title>\n<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">\n<style>\n  body{font:14px/1.5 system-ui,sans-serif;max-width:32rem;margin:12vh auto;padding:0 16px;text-align:center;color:#222}\n  @media(prefers-color-scheme:dark){body{background:#111;color:#eee}}\n</style>\n</head>\n<body>\n<h1>Terminal not supported</h1>\n<p>" + html.EscapeString(terminalNotSupportedMessage) + "</p>\n</body>\n</html>"))
		return
	}
	writeJSON(w, http.StatusForbidden, map[string]string{"error": terminalNotSupportedMessage})
}

// wantsHTMLResponse mirrors the hosted proxy rule: a browser document or
// frame navigation gets the page, a fetch or program gets JSON. A WebSocket
// upgrade is never HTML, even when the browser also sent Accept: text/html.
func wantsHTMLResponse(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Dest")) {
	case "document", "iframe", "frame":
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	return strings.Contains(accept, "text/html") && !strings.Contains(accept, "application/json")
}
