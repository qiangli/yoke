// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/coopauth"
)

// todayFrameCSP locks down the sandboxed Today feed frame: no network at all,
// inline scripts and styles only, images/fonts as data URLs only, no forms,
// no subframes, no base-uri rewrite.
// besidePaths lists the pages this visitor may open beside the chat on Today:
// those that report the view and that a paired device was given.
func (s *server) besidePaths(r *http.Request) []string {
	d, paired := pairedDevice(r)
	var out []string
	for _, p := range s.requestPanels(r) {
		if p.Available && panelPath.MatchString(p.Path) && slices.Contains(p.Views, atlas.WebViewBeside) && (!paired || s.deviceAllows(d, p.Path)) {
			out = append(out, p.Path)
		}
	}
	return out
}

var panelPath = regexp.MustCompile(`^/[a-z0-9-]+/$`)

// todayPageFrames keeps the srcdoc feed frame from navigating itself anywhere
// but to the pages in paths, which the person can open beside the chat. Behind a
// prefix the outside address is not known here, so nothing is allowed and the
// page follows the link instead.
func todayPageFrames(r *http.Request, paths []string) string {
	if len(paths) == 0 || r.Header.Get(coopauth.HdrForwardedPrefix) != "" || !plainHost.MatchString(r.Host) {
		return "frame-src 'none'"
	}
	return "frame-src " + r.Host + strings.Join(paths, " "+r.Host)
}

var plainHost = regexp.MustCompile(`^[A-Za-z0-9.-]+(:[0-9]+)?$`)

const todayFrameCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-src 'none'; object-src 'none'; media-src 'none'"

// todayFrameHeaderCSP adds the sandbox directive when /today/feed is opened
// directly as its own document so it keeps an opaque origin even outside iframe.
const todayFrameHeaderCSP = "sandbox allow-scripts; " + todayFrameCSP

// todayDirectSubpathCSP sandboxes any other passed-through path served under
// /today/ (other than data.json, view.json and hosted relay responses).
const todayDirectSubpathCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; font-src data:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-src 'none'; object-src 'none'; media-src 'none'"

var todayGroupNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// configuredTodayDefaultsGroup reads apps/today/defaults-from under the Bashy
// home. Only a valid group name other than "today" is returned.
func (s *server) configuredTodayDefaultsGroup() string {
	home, err := s.opts.Shape.home()
	if err != nil || home == "" {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, "apps", "today", "defaults-from"))
	if err != nil {
		return ""
	}
	group := strings.TrimSpace(string(raw))
	if group == "" || group == "today" || !todayGroupNameRe.MatchString(group) {
		return ""
	}
	return group
}

// todayFrameBridgeScriptTemplate runs inside the opaque-origin srcdoc frame
// before any feed script. It adapts legacy ./data.json, ./view.json,
// ../api/apps, and (when configured) ../<defaults>/view.json fetches plus
// navigator.clipboard.writeText to the fixed 5-call bridge: today.read,
// view.read, apps.read, clipboard.copy, size.
const todayFrameBridgeScriptTemplate = `<script>
(function () {
  'use strict';
  const CONFIGURED_DEFAULTS = __TODAY_DEFAULTS_JSON__;

  // Navigation inside srcdoc would replace the feed with a sandboxed
  // console. A genuine click opens a separate page without an opener.
  document.addEventListener('click', function (ev) {
    const a = ev.target.closest && ev.target.closest('a[href]');
    if (a && ev.isTrusted) {
      a.target = '_blank';
      a.rel = 'noopener noreferrer';
    }
  }, true);
  const pending = new Map();
  let answeredReads = 0;
  let seq = 0;
  let disallowedFetch = false;
  let answeredRead = false;

  window.addEventListener('message', function (ev) {
    if (ev.source !== window.parent) return;
    const msg = ev.data;
    if (!msg || msg.bridge !== 'today' || !pending.has(msg.id)) return;
    const entry = pending.get(msg.id);
    pending.delete(msg.id);
    if (msg.error) entry.reject(new Error(msg.error));
    else entry.resolve(msg.result);
    if (entry.call === 'today.read') answeredReads += 1;
    // Content usually renders just after an answer: report the size again
    // so a waiting parent never has to act on the loading size.
    setTimeout(reportSize, 30);
    setTimeout(reportSize, 250);
  });

  function callBridge(call, extra) {
    return new Promise(function (resolve, reject) {
      const id = ++seq;
      pending.set(id, { resolve: resolve, reject: reject, call: call });
      const payload = Object.assign({ bridge: 'today', id: id, call: call }, extra || {});
      window.parent.postMessage(payload, '*');
    });
  }

  function jsonResponse(data) {
    return new Response(JSON.stringify(data), {
      status: 200,
      headers: { 'Content-Type': 'application/json' }
    });
  }

  function normalizeFetchPath(input) {
    const raw = typeof input === 'string' ? input : (input && input.url) || '';
    const clean = raw.split('?')[0].split('#')[0];
    if (clean === './data.json' || clean === 'data.json') return 'today.read';
    if (clean === './view.json' || clean === 'view.json') return 'view.read';
    if (CONFIGURED_DEFAULTS && clean === '../' + encodeURIComponent(CONFIGURED_DEFAULTS) + '/view.json') {
      return 'view.read';
    }
    if (clean === '../api/apps' || clean === '/api/apps') return 'apps.read';
    return '';
  }

  window.fetch = function (input) {
    const bridgeCall = normalizeFetchPath(input);
    if (!bridgeCall) {
      disallowedFetch = true;
      return Promise.reject(new TypeError('network disabled in today frame'));
    }
    answeredRead = true;
    return callBridge(bridgeCall).then(function (data) {
      if (bridgeCall === 'apps.read' && Array.isArray(data)) {
        return jsonResponse({
          apps: data.map(function (name) {
            return { name: name, available: true, status: 'ready' };
          })
        });
      }
      return jsonResponse(data);
    });
  };

  function writeText(text) {
    return callBridge('clipboard.copy', { text: String(text == null ? '' : text) });
  }
  try {
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText: writeText }
    });
  } catch (e) {
    if (navigator.clipboard) {
      try { navigator.clipboard.writeText = writeText; } catch (_) {}
    }
  }

  function reportSize() {
    const bodyText = document.body ? document.body.innerText.trim() : '';
    if (disallowedFetch && !bodyText) {
      window.parent.postMessage({ bridge: 'today', call: 'size', height: 0, auto: 1, reads: answeredReads, waiting: pending.size }, '*');
      return;
    }
    const h = Math.max(
      document.documentElement ? document.documentElement.scrollHeight : 0,
      document.body ? document.body.scrollHeight : 0
    );
    if (h > 0) {
      window.parent.postMessage({ bridge: 'today', call: 'size', height: h, auto: 1, reads: answeredReads, waiting: pending.size }, '*');
    }
  }

  function checkEmptyFallback() {
    const bodyText = document.body ? document.body.innerText.trim() : '';
    if (disallowedFetch && !bodyText) {
      window.parent.postMessage({ bridge: 'today', call: 'size', height: 0, auto: 1, reads: answeredReads, waiting: pending.size }, '*');
    } else if (disallowedFetch && !answeredRead && bodyText.length < 16) {
      window.parent.postMessage({ bridge: 'today', call: 'size', height: 0, auto: 1, reads: answeredReads, waiting: pending.size }, '*');
    } else {
      reportSize();
    }
  }

  window.addEventListener('load', function () {
    reportSize();
    setTimeout(checkEmptyFallback, 200);
  });

  if (typeof ResizeObserver === 'function') {
    window.addEventListener('DOMContentLoaded', function () {
      if (document.body) {
        new ResizeObserver(reportSize).observe(document.body);
      }
    });
  }

  if (typeof MutationObserver === 'function') {
    window.addEventListener('DOMContentLoaded', function () {
      if (document.body) {
        let queued = false;
        new MutationObserver(function () {
          if (queued) return;
          queued = true;
          setTimeout(function () { queued = false; reportSize(); }, 30);
        }).observe(document.body, { childList: true, subtree: true, characterData: true });
      }
    });
  }
})();
</script>`

// todayFrameBaseStyle gives a feed with no font of its own the console's, so
// it matches the chat beside it. Any rule in the feed wins over it.
const todayFrameBaseStyle = `<style>:where(html){font:15px/1.5 ui-sans-serif,system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}</style>
`

// wrapTodayFeedHTML unconditionally emits our own doctype, CSP meta tag and
// bridge bootstrap script BEFORE any bytes of the shaped feed. It never parses
// or searches the feed for <head>, so comments or scripts placed before <head>
// cannot escape the policy or bridge.
func wrapTodayFeedHTML(raw []byte, defaultsGroup string) []byte {
	dgJSON, _ := json.Marshal(defaultsGroup)
	script := strings.Replace(todayFrameBridgeScriptTemplate, "__TODAY_DEFAULTS_JSON__", string(dgJSON), 1)
	prefix := "<!doctype html>\n<meta http-equiv=\"Content-Security-Policy\" content=\"" + todayFrameCSP + "\">\n" + todayFrameBaseStyle + script + "\n"
	var out bytes.Buffer
	out.Grow(len(prefix) + len(raw))
	out.WriteString(prefix)
	out.Write(raw)
	return out.Bytes()
}

// isTodayRelayed reports whether r arrived through a hosted relay prefix rather
// than directly at the local console's /today/ mount. Uses the existing
// coopauth.ArrivedViaCloud helper together with the mount prefix check.
func isTodayRelayed(r *http.Request) bool {
	if !coopauth.ArrivedViaCloud(r) {
		return false
	}
	pfx := strings.TrimSuffix(r.Header.Get(coopauth.HdrForwardedPrefix), "/")
	return pfx != "/today"
}

// cspLockResponseWriter enforces our sandbox Content-Security-Policy header on
// every local answer passed through under /today/, ignoring any CSP header the
// agent-written shaped server tries to set.
type cspLockResponseWriter struct {
	http.ResponseWriter
	csp         string
	wroteHeader bool
}

func (w *cspLockResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		w.Header().Set("Content-Security-Policy", w.csp)
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *cspLockResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// todayFrameHandler serves the core Today console page at /today/ and wraps
// the shaped feed HTML at /today/feed. Every other local answer under /today/
// (including data.json and view.json) is locked with our sandbox CSP header so
// an agent-written shaped server can never replace our policy or serve active
// HTML in the console's origin. The relay keeps its own document with the local mark.
func (s *server) todayFrameHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isTodayRelayed(r) {
			withAllAppsButton(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				serveRelayedToday(w, r, next)
			}), "/today", nil).ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/stream" {
			// The stream only ever carries what the gated polled read
			// already serves, to the same signed-in page.
			var allowed func() bool
			if id := todayDevice(r); id != "" {
				allowed = func() bool {
					user, via := s.userOf(r)
					_, sessionID, ok := splitDeviceSubject(user)
					if !ok || via != "session" || sessionID != id {
						return false
					}
					state, err := s.pairing.load()
					if err != nil {
						return false
					}
					d, live := state.findDevice(id, time.Now())
					return live && d.Peer == nil && s.scopeAllows(d.Scope, "/today/stream")
				}
			}
			s.todayStream(r, next).serveStream(w, r, allowed)
			return
		}
		switch r.URL.Path {
		case "/today.webmanifest":
			// Reached as /today/today.webmanifest at the console's own mount,
			// so coopauth.Mount has already set the forwarded prefix to this
			// place's own path (loopback or behind outpost's tunnel alike) —
			// use it verbatim as scope, never the wider prefix today.html's
			// own <base href> strips down to.
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				writeTodayManifest(w, coopauth.BasePrefix(r)+"/", "../assets/")
				return
			}
		case "/", "/index.html":
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				r2 := r.Clone(r.Context())
				r2.Header = r.Header.Clone()
				if pfx := strings.TrimSuffix(r2.Header.Get(coopauth.HdrForwardedPrefix), "/"); strings.HasSuffix(pfx, "/today") {
					r2.Header.Set(coopauth.HdrForwardedPrefix, strings.TrimSuffix(pfx, "/today"))
				}
				w.Header().Set("Content-Security-Policy", todayPageFrames(r2, s.besidePaths(r2)))
				s.servePageFile(w, r2, "today.html")
				return
			}
		case "/feed", "/feed/":
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				rec := httptest.NewRecorder()
				r2 := r.Clone(r.Context())
				u := *r.URL
				u.Path = "/"
				r2.URL = &u
				next.ServeHTTP(rec, r2)
				res := rec.Result()
				defer res.Body.Close()
				if res.StatusCode != http.StatusOK {
					w.Header().Set("Content-Security-Policy", todayFrameHeaderCSP)
					w.WriteHeader(res.StatusCode)
					_, _ = w.Write(rec.Body.Bytes())
					return
				}
				defaultsGroup := s.configuredTodayDefaultsGroup()
				wrapped := wrapTodayFeedHTML(rec.Body.Bytes(), defaultsGroup)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "private, no-store")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Security-Policy", todayFrameHeaderCSP)
				if defaultsGroup != "" {
					w.Header().Set("X-Today-Defaults", defaultsGroup)
				}
				w.WriteHeader(http.StatusOK)
				if r.Method != http.MethodHead {
					_, _ = w.Write(wrapped)
				}
				return
			}
		}
		locked := &cspLockResponseWriter{ResponseWriter: w, csp: todayDirectSubpathCSP}
		locked.Header().Set("Content-Security-Policy", todayDirectSubpathCSP)
		next.ServeHTTP(locked, r)
	})
}
