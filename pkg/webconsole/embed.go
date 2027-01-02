// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html"
	"io"
	"io/fs"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/coopauth"
)

// The start page is embedded UNCONDITIONALLY — no build tag.
//
// pkg/meet keeps its SPA behind -tags meetspa and leaves web/dist untracked;
// the console cannot, because the console is meant to be ALWAYS available, and
// with no tag to hide behind an unbuilt bundle would be a COMPILE error for
// everyone rather than a missing page for the few.
//
// So the embedded bytes live in artifact/, which is TRACKED, while the SPA's own
// build output (web/dist/) stays ignored like meet's. The two are deliberately
// different directories: dist/ is scratch that every local build churns, and
// artifact/ is "these bytes ship" — promoted into the tree by the build script
// as a reviewable act rather than as a side effect of whoever last ran vite.
//
// The cost of tracking is the mirror image of the build break it prevents: a
// stale bundle ships silently. That is what the release verification gate exists
// to catch.
//
//go:embed all:artifact
var spaEmbed embed.FS

var spaFS fs.FS

func init() {
	if sub, err := fs.Sub(spaEmbed, "artifact"); err == nil {
		spaFS = sub
	}
}

// assetRef matches a local relative src=/href= in the page markup.
var assetRef = regexp.MustCompile(`(src|href)="([A-Za-z0-9_./-]+\.(?:js|css))"`)

// versionAssets stamps every local asset reference with a content version.
//
// The ETag alone is not enough to rescue a browser that ALREADY cached an asset
// back when the server sent no validator at all: with nothing to revalidate
// against it may not even ask, and it keeps running the old script past any
// number of reloads. The HTML itself is no-store, so a version in the query
// string is fetched fresh every time and pins the exact bytes the page expects.
//
// This is why a fixed bug can keep reproducing on the reporter's machine while
// every server-side check says the fix shipped.
//
// A page served from a principal's shaped revision (console_shaped.go) is
// stamped with that revision instead: every asset it names resolves per
// principal, so the embedded content tags would pin the wrong bytes.
func versionAssets(doc []byte, revision string) []byte {
	return assetRef.ReplaceAllFunc(doc, func(m []byte) []byte {
		g := assetRef.FindSubmatch(m)
		name := string(g[2])
		tag := revision
		if tag == "" {
			tag = strings.Trim(etagFor(name), `"`)
			if tag == "0" {
				return m // not an embedded asset; leave it alone
			}
		}
		return []byte(string(g[1]) + `="` + name + `?v=` + tag + `"`)
	})
}

// etagFor returns a strong ETag over an embedded file's bytes, computed once.
//
// Keyed on content rather than a build stamp so a rebuild that does not change
// an asset still answers 304, and any change to it always busts the cache.
func etagFor(name string) string {
	etagOnce.Do(func() { etags = map[string]string{} })
	etagMu.Lock()
	defer etagMu.Unlock()
	if tag, ok := etags[name]; ok {
		return tag
	}
	tag := `"0"`
	if b, err := fs.ReadFile(spaFS, name); err == nil {
		sum := sha256.Sum256(b)
		tag = `"` + hex.EncodeToString(sum[:8]) + `"`
	}
	etags[name] = tag
	return tag
}

var (
	etagOnce sync.Once
	etagMu   sync.Mutex
	etags    map[string]string
)

// handleTermPage serves the standalone terminal page.
//
// It is served from the LAUNCHER's root rather than from under the /term mount
// so its <base href> is the launcher's: one place holds the vendored xterm
// bundle, and the page can address the socket as "term/ws" and the launcher as
// "./" without knowing how deep it is mounted.
func (s *server) handleTermPage(w http.ResponseWriter, r *http.Request) {
	s.servePageFile(w, r, "term.html")
}

// handleSPA serves the start page, falling back to index.html so client-side
// routes survive a reload.
func (s *server) handleSPA(w http.ResponseWriter, r *http.Request) {
	if spaFS == nil {
		http.Error(w, "console UI missing from this build", http.StatusInternalServerError)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name != "" {
		// A principal's shaped revision supplies the asset when it has one
		// (console_shaped.go); protected assets and everyone else come from
		// the embedded bytes.
		if body, c, ok := s.consoleAsset(r, name); ok {
			serveRevisionAsset(w, r, name, body, c)
			return
		}
		if serveEmbeddedAsset(w, r, name) {
			return
		}
	}
	s.servePageFile(w, r, "index.html")
}

// serveEmbeddedAsset writes an embedded non-page asset and reports whether
// name was one. A page name falls through to the caller.
func serveEmbeddedAsset(w http.ResponseWriter, r *http.Request, name string) bool {
	if spaFS == nil {
		return false
	}
	f, err := spaFS.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		return false
	}
	// Embedded files carry a ZERO modtime, so without an explicit
	// validator a browser has nothing to revalidate against and
	// applies heuristic caching — it keeps serving the previous
	// build's script forever. That is not a cosmetic staleness: the
	// launcher shipped a version whose tiles opened apps in an
	// iframe, and after the fix the old script kept running from
	// cache, so the bug looked unfixed.
	//
	// no-cache means "revalidate every time", not "do not store":
	// with the content ETag below an unchanged asset costs a 304.
	w.Header().Set("ETag", etagFor(name))
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFileFS(w, r, spaFS, name)
	return true
}

// serveRevisionAsset writes an asset from a principal's shaped revision:
// per-principal content behind one URL, so no shared cache may keep it, and
// the blob hash is the validator.
func serveRevisionAsset(w http.ResponseWriter, r *http.Request, name string, body []byte, c *object.Commit) {
	w.Header().Set("ETag", `"`+c.Hash.String()[:16]+`"`)
	w.Header().Set("Cache-Control", "no-cache, private")
	w.Header().Set("Vary", "Cookie")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

// servePageFile writes an embedded HTML page with <base href> injected for the
// CURRENT mount.
//
// The href is computed per request, not at build time, because the same binary
// is reached at / on loopback and at /matrix/h/<host>/app/console/ through the
// tunnel — and, when the console mounts a panel, one level deeper again. The
// trailing slash is the entire mechanism: a page that builds every URL as
// new URL(x, document.baseURI) then needs no per-mount configuration.
func (s *server) servePageFile(w http.ResponseWriter, r *http.Request, name string) {
	if spaFS == nil {
		http.Error(w, "console UI missing from this build", http.StatusInternalServerError)
		return
	}
	// The page is the principal's shaped revision when they have one and the
	// page is shapeable; otherwise the embedded bytes (console_shaped.go).
	var doc []byte
	revision := ""
	rev := s.consoleRevision(r)
	if body, c, ok := consoleAssetFrom(rev, name); ok {
		doc, revision = body, c.Hash.String()[:12]
		w.Header().Set("Vary", "Cookie")
	} else {
		f, err := spaFS.Open(name)
		if err != nil {
			http.Error(w, "console UI missing from this build", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		doc, err = io.ReadAll(f)
		if err != nil {
			http.Error(w, "console UI unreadable", http.StatusInternalServerError)
			return
		}
	}
	if name == "today.html" || name == "team.html" || name == "board.html" {
		links := s.pageLinks(r, name)
		doc = bytes.Replace(doc, []byte("<!--page-links-->"), []byte(links), 1)
	}
	doc = s.injectTopBar(r, doc, name)
	if name == "index.html" || name == "today.html" {
		user, via := s.userOf(r)
		_, _, device := splitDeviceSubject(user)
		var panel, button, dialog []byte
		if !device && via != "cloud" {
			panel, _ = spaEmbed.ReadFile("artifact/phone_access.html")
			if s.opts.phone != nil {
				panel = bytes.Replace(panel, []byte(`id="pair-section"`), []byte(`id="pair-section" data-managed`), 1)
			}
			button = []byte(`<button type="button" id="today-phone" class="iconbtn" aria-label="Open on your phone" title="Open on your phone" aria-haspopup="dialog"><svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><rect x="6" y="2" width="12" height="20" rx="3"/><path d="M11 18h2"/></svg></button>`)
			dialog = []byte(`<dialog id="settings" aria-label="Phone access"><form method="dialog" class="sheet"><button class="btn" style="float:right">Close</button><h2>Phone access</h2><!--phone-panel--></form></dialog><script src="phone_access.js"></script>`)
		}
		doc = bytes.Replace(doc, []byte("<!--phone-button-->"), button, 1)
		doc = bytes.Replace(doc, []byte("<!--phone-dialog-->"), dialog, 1)
		doc = bytes.Replace(doc, []byte("<!--phone-panel-->"), panel, 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	out := versionAssets(injectChrome(injectBase(doc, coopauth.BaseHref(r)), name, s.openAppsMode()), revision)
	if consoleProtectedAsset(name) {
		// A protected page loads only embedded assets, whoever is asking.
		out = rebaseAssets(out)
	}
	// The common Genie button rides on every launcher page, last, so no
	// asset rewrite above ever sees its tag (genie.go). Its placement is
	// the principal's shaped config when they have one.
	out = injectGenie(out, s.consoleGenieTag(r, rev, name))
	_, _ = w.Write(out)
}

// pageLinks writes the header's app links: Today, Sprint and Team, then "…" with
// every app this visitor may open. page_links.js puts the starred ones first.
func (s *server) pageLinks(r *http.Request, page string) string {
	d, paired := pairedDevice(r)
	type app struct{ name, path, label string }
	here := map[string]string{"today.html": "today", "board.html": "sprint", "team.html": "team"}[page]
	public, newTab := false, s.openAppsMode() == OpenNewTab
	allowed := func(path string) bool { return !paired || s.deviceAllows(d, "/"+path) }
	held := s.besidePaths(r)
	link := func(a app) string {
		current, beside := "", ""
		if a.name == here {
			current = ` aria-current="page"`
		}
		if newTab && !slices.Contains([]string{"today", "sprint", "team"}, a.name) { // as a tile on Apps does
			beside = ` target="_blank" rel="noopener"`
		} else if slices.Contains(held, "/"+a.path) {
			beside = " data-beside"
		}
		return `<a href="` + html.EscapeString(a.path) + `" data-app="` + html.EscapeString(a.name) + `"` + beside + current + `>` + html.EscapeString(a.label) + `</a>`
	}
	var out strings.Builder
	var all []app
	for _, a := range []app{{"today", "today/", "Brief"}, {"sprint", "sprint/", "Sprint"}, {"team", "team/", "Team"}} {
		if !allowed(a.path) {
			continue
		}
		if a.name == "today" && page != "today.html" && !s.todayReady(r) {
			out.WriteString(`<span class="hint">To use Brief, run <code>bashy brief install</code> on your computer.</span>`)
			continue
		}
		out.WriteString(link(a))
		all = append(all, a)
	}
	usual := len(all)
	for _, p := range s.requestPanels(r) {
		if p.Name == here && (p.Auth == AuthPublic || p.Auth == AuthCustom) {
			public = true // it does not tell a stranger what else is here
		}
		path := strings.TrimPrefix(p.Path, "/")
		if !p.Available || path == "" || !allowed(path) || slices.Contains([]string{"today", "sprint", "team"}, p.Name) {
			continue
		}
		all = append(all, app{p.Name, path, p.Label})
	}
	if len(all) == usual || public {
		return out.String()
	}
	slices.SortStableFunc(all, func(a, b app) int { return strings.Compare(strings.ToLower(a.label), strings.ToLower(b.label)) })
	out.WriteString(`<details class="page-more"><summary aria-label="All apps" title="All apps">…</summary><div class="page-menu">`)
	for _, a := range all {
		out.WriteString(link(a))
	}
	out.WriteString(`</div></details>`)
	return out.String()
}

// injectTopBar adds what the top of every page shares: the header's chat icon,
// bell and settings, the Needs you box where the page has none of its own, and on
// Apps, Team and Sprint the stats strip. page_links.js fills them and follows the two settings. Each part is
// written only for a visitor who may read its record.
func (s *server) injectTopBar(r *http.Request, doc []byte, page string) []byte {
	if !slices.Contains([]string{"index.html", "today.html", "team.html", "board.html"}, page) {
		return doc
	}
	here := map[string]string{"today.html": "today", "board.html": "sprint", "team.html": "team"}[page]
	d, paired := pairedDevice(r)
	allowed := func(path string) bool { return !paired || s.deviceAllows(d, path) }
	sprint := false
	for _, p := range s.requestPanels(r) {
		sprint = sprint || p.Name == "sprint" && p.Available
		if p.Name == here && (p.Auth == AuthPublic || p.Auth == AuthCustom) {
			return doc // it does not tell a stranger what waits here
		}
	}
	needs, stats := sprint && allowed("/api/sprint/needs"), s.todayReady(r) && allowed("/today/data.json")
	icon := func(path string) string {
		return `<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">` + path + `</svg>`
	}
	tools := ""
	if stats { // Today is there, and with it the chat
		tag, attrs := "a", `href="today/"`
		if page == "index.html" {
			tag, attrs = "button", `type="button" aria-controls="today-chat-slot" aria-expanded="false"`
			doc = bytes.Replace(doc, []byte("</main>"), []byte(`</main><section id="today-chat-slot" aria-label="Assistant chat" hidden></section>`), 1)
		} else if page == "today.html" {
			tag, attrs = "button", `type="button" hidden` // until its chat is closed (today_chat.js)
		}
		tools += `<` + tag + ` id="chat-btn" class="iconbtn" ` + attrs + ` title="Show chat" aria-label="Show chat">` + icon(`<path d="M21 12a8 8 0 0 1-8 8H4l2-3.2A8 8 0 1 1 21 12z"/>`) + `</` + tag + `>`
	}
	if needs {
		tools += `<a id="needs-btn" class="iconbtn" href="sprint/#needs" hidden>` + icon(`<path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 0 1-3.4 0"/>`) + `<b></b></a>`
	}
	at := `<button id="theme-btn"` // Apps has the whole Settings beside it
	if page != "index.html" {
		at = "</header>"
		tools += `<details id="look-menu" class="page-more"><summary class="iconbtn" title="Settings" aria-label="Settings">` + icon(`<path d="M4 7h10M18 7h2M4 17h2M10 17h10"/><circle cx="16" cy="7" r="2"/><circle cx="8" cy="17" r="2"/>`) + `</summary><div class="page-menu"><h2>Show on every page</h2>` +
			`<label><input type="checkbox" data-look="showNeeds"> Needs you</label><label><input type="checkbox" data-look="showStats"> Stats</label><a href="./#settings">All settings</a></div></details>`
	}
	doc = bytes.Replace(doc, []byte(at), []byte(tools+at), 1)
	box := `<bashy-needs id="top-needs"></bashy-needs><script src="stats.js"></script>`
	if page == "today.html" && needs { // its stats strip and its list of requests are its own
		return bytes.Replace(doc, []byte("<!--top-needs-->"), []byte(box), 1)
	}
	const pulse = `<bashy-pulse id="top-stats" role="group" aria-label="Your day at a glance" placeholder="0 agents live · 0 sprints running · 0 todos open · 0 of 0 machines online · cpu 0% · mem 0% · disk 0% · quota left 0% · 0 decisions"></bashy-pulse><script defer src="pulse.js"></script>`
	if page == "board.html" && stats {
		return bytes.Replace(doc, []byte("<!--board-pulse-->"), []byte(pulse), 1)
	}
	if page != "index.html" && page != "team.html" || !needs && !stats {
		return doc
	}
	strip := `</header><div id="top-strip">`
	if needs {
		strip += box
	}
	if stats {
		strip += pulse
	}
	return bytes.Replace(doc, []byte("</header>"), []byte(strip+`</div>`), 1)
}

// todayReady reports whether a link to Today opens it: the app is registered
// and, for one served from a folder, the folder is there.
func (s *server) todayReady(r *http.Request) bool {
	for _, p := range s.requestPanels(r) {
		if p.Name != "today" || !p.Available {
			continue
		}
		dir := p.ShapedSource + p.SiteSource // at most one is set
		if dir == "" {
			return true
		}
		st, err := os.Stat(dir)
		return err == nil && st.IsDir()
	}
	return false
}

// injectChrome adds the console's shared chrome — the copyright footer on
// every page, plus the header button back to the launcher on every standalone
// managed-app page (term.html, board.html, mb.html) when apps open in the
// SAME tab — server-side, once, here.
//
// The mode is the persisted global "Open apps" setting, and the two halves of
// the contract hold together: in same-tab mode an app REPLACES the launcher,
// so the app needs an in-page way back (the button); in new-tab mode the
// launcher is still sitting in the tab behind the app, so the button would
// duplicate the browser's own affordance and is omitted. The footer is
// mode-independent — every page states the same copyright.
//
// All of this exists so the markup is not hand-copied into every embedded
// HTML file: index.html already owns a richer footer with live build/session
// detail (rendered client-side by app.js), so this only appends the copyright
// line to it; a managed app has no such footer at all, so this builds the
// whole thing. Either way the text and the button are defined in exactly one
// place.
func injectChrome(doc []byte, name, openApps string) []byte {
	if name == "index.html" {
		// Seed the cheap persisted mode before catalog tiles become clickable;
		// the independent look request may arrive later.
		mode := OpenSameTab
		if openApps == OpenNewTab {
			mode = OpenNewTab
		}
		doc = bytes.Replace(doc, []byte("<body>"), []byte(`<body data-open-apps="`+mode+`">`), 1)
		// index.html's own <footer id="foot"> already carries the version
		// detail (#foot-left / #foot-build / #foot-right) — leave it alone
		// and only append the copyright line inside it.
		return insertBeforeLast(doc, "</footer>", chromeCopyrightHTML())
	}
	// A managed app carries no version detail — the mark next to the wordmark
	// and the build line in the footer are the launcher's own, not repeated
	// here — only the copyright line, in a footer of its own.
	// Today, Sprint and Team open one another in this tab whatever the setting
	// is, so they always have the way back to Apps, where Settings and Sign out
	// are. Their links to other apps follow the setting (pageLinks).
	if openApps != OpenNewTab || bytes.Contains(doc, []byte(`class="page-links"`)) {
		// Same-tab mode (the default, and the fail-safe for any unknown
		// value): the app replaced the launcher, so the return control is
		// part of the page itself.
		//
		// It goes in the CONSOLE BAR, which is not necessarily the page's last
		// <header>: the inbox has a second one over its message list, so
		// appending before the final </header> filed the return control inside
		// the content area — a per-page position for a control that is the same
		// control everywhere.
		doc = insertBeforeCloseOf(doc, `<header id="bar"`, "</header>", allAppsButtonHTML())
	}
	doc = insertBeforeLast(doc, "</body>", `<footer id="app-foot">`+chromeCopyrightHTML()+`</footer>`+"\n")
	return doc
}

// chromeCopyrightHTML is the one statement of the copyright line, shared by
// the launcher and every managed app so it reads identically everywhere.
//
// The year is intentionally fixed by the product copy, not derived from the
// server clock. Static, server-owned text only; nothing a client can influence
// reaches this string.
func chromeCopyrightHTML() string {
	return `<span id="copyright">&copy; 2026 qiangli. All rights reserved.</span>`
}

// allAppsButtonHTML is the header button every managed app carries to return
// to the central launcher in same-tab mode. It is appended last inside
// <header id="bar">, so it lands rightmost after whatever app-specific header
// content precedes it — the same #bar/.iconbtn/.spacer layout language the
// launcher's own header buttons use, and the same relative-URL ("./" against
// <base href>) routing the brand mark and every other in-console link already
// relies on, which is what keeps it correct under a route prefix.
func allAppsButtonHTML() string {
	return allAppsButtonHTMLWith("iconbtn", "./")
}

// allAppsButtonHTMLWith builds the single shared "All apps" return link for
// both console-owned pages and mounted/proxied app pages.
func allAppsButtonHTMLWith(class, href string) string {
	return `<a id="all-apps-btn" class="` + html.EscapeString(class) + `" href="` + html.EscapeString(href) + `" title="All apps" aria-label="Back to all apps">` +
		`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">` +
		`<rect x="3" y="3" width="7" height="7" rx="1.5"/><rect x="14" y="3" width="7" height="7" rx="1.5"/>` +
		`<rect x="3" y="14" width="7" height="7" rx="1.5"/><rect x="14" y="14" width="7" height="7" rx="1.5"/>` +
		`</svg></a>`
}

// insertBeforeCloseOf inserts text immediately before the close tag that ends
// the element opened by open — the FIRST close after it, which is the right one
// because the console's bar never nests another element of the same kind.
//
// A page with no such element falls back to the last close tag, which is what
// this did before there was a page with two of them.
func insertBeforeCloseOf(doc []byte, openTag, closeTag, insert string) []byte {
	i := bytes.Index(doc, []byte(openTag))
	if i < 0 {
		return insertBeforeLast(doc, closeTag, insert)
	}
	j := bytes.Index(doc[i:], []byte(closeTag))
	if j < 0 {
		return doc
	}
	at := i + j
	out := make([]byte, 0, len(doc)+len(insert))
	out = append(out, doc[:at]...)
	out = append(out, insert...)
	out = append(out, doc[at:]...)
	return out
}

// insertBeforeLast inserts text immediately before the last occurrence of
// marker, or returns doc unchanged if marker is absent — a page missing its
// own closing tag is a bug this should surface as a broken page, not a panic.
func insertBeforeLast(doc []byte, marker, insert string) []byte {
	i := bytes.LastIndex(doc, []byte(marker))
	if i < 0 {
		return doc
	}
	out := make([]byte, 0, len(doc)+len(insert))
	out = append(out, doc[:i]...)
	out = append(out, insert...)
	out = append(out, doc[i:]...)
	return out
}

// injectBase rewrites (or inserts) the document's <base href>.
func injectBase(doc []byte, href string) []byte {
	if i := bytes.Index(doc, []byte("<base href=\"")); i >= 0 {
		start := i + len("<base href=\"")
		if end := bytes.IndexByte(doc[start:], '"'); end >= 0 {
			out := make([]byte, 0, len(doc)+len(href))
			out = append(out, doc[:start]...)
			out = append(out, href...)
			out = append(out, doc[start+end:]...)
			return out
		}
	}
	if i := bytes.Index(doc, []byte("<head>")); i >= 0 {
		at := i + len("<head>")
		tag := "\n    <base href=\"" + href + "\">"
		out := make([]byte, 0, len(doc)+len(tag))
		out = append(out, doc[:at]...)
		out = append(out, tag...)
		out = append(out, doc[at:]...)
		return out
	}
	return doc
}
