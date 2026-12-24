package live

import (
	"fmt"
	"mime"
	"net/http"
	"strings"
)

// The hub commands the owner's signed-in browser, so no web page may talk
// to it. A page's request gives itself away: a browser puts the page's
// origin on every socket and every POST, and a page that points its own
// name at this computer still sends that name as Host. Programs (the
// command line, the tray) send no Origin; the extension's sockets carry the
// extension's own. The extension's id is not pinned: an unpacked copy gets
// another id on each computer.

// admit refuses, before any route, a request that a web page could have
// made. It reports whether the request may go on.
func (h *hub) admit(w http.ResponseWriter, r *http.Request) bool {
	origins := r.Header.Values("Origin")
	deny := func(code int, why string) bool {
		http.Error(w, fmt.Sprintf("live: %s; from a program, send JSON (Content-Type: application/json) to http://%s without an Origin header, or use: bashy browser",
			why, h.addr), code)
		return false
	}
	if !loopbackHost(r) {
		return deny(http.StatusForbidden, "this name is not the hub's")
	}
	p := r.URL.Path
	switch {
	case p == "/ws", p == "/mux":
		if (len(origins) > 0 || r.Header.Get("Sec-Fetch-Site") != "") && !fromExtension(r) {
			return deny(http.StatusForbidden, "only the bashy browser extension may open this socket")
		}
		return true
	case strings.HasPrefix(p, "/sheet/") && strings.HasSuffix(p, "/secret"):
		return true // the sheet's own page asks; handleSheetSecret checks it
	}
	if len(origins) > 0 {
		return deny(http.StatusForbidden, "web pages may not call the hub")
	}
	if !strings.HasPrefix(p, "/sheet/") { // a sheet is opened as a page, from anywhere
		switch r.Header.Get("Sec-Fetch-Site") {
		case "", "none", "same-origin":
		default:
			return deny(http.StatusForbidden, "web pages may not call the hub")
		}
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			return deny(http.StatusUnsupportedMediaType, "the body must be JSON")
		}
	}
	return true
}

// fromExtension reports whether a socket's handshake carries exactly one
// Origin, a browser extension's.
func fromExtension(r *http.Request) bool {
	o := r.Header.Values("Origin")
	return len(o) == 1 && extensionOrigin(o[0])
}
