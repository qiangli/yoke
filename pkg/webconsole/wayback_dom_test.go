// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// TestEveryTileHasWayBackToApps opens every tile of a fixture console in the
// same tab, verifies the shared top-right "All apps" button is visible and clear
// of the app's own header controls, clicks it, and verifies landing back on
// Apps — once plain (1280x800), once under a route prefix, and once at phone
// width (390x844). It also checks that new-tab mode (outside Brief, Sprint and
// Team) and a standalone upstream app omit the control.
func TestEveryTileHasWayBackToApps(t *testing.T) {
	startUpstream := func(h http.Handler) (*httptest.Server, int) {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv, srv.Listener.Addr().(*net.TCPAddr).Port
	}

	// Outpost-shaped upstream: own header with an action button on the right,
	// plus an SSE endpoint to confirm live connections stay streaming.
	outpostSrv, outpostPort := startUpstream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
			fl, ok := w.(http.Flusher)
			if !ok {
				http.Error(w, "no flusher", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte("data: live-ok\n\n"))
			fl.Flush()
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>outpost admin</title>
<style>
  body { margin: 0; padding: 2rem; max-width: 720px; font-family: system-ui, sans-serif; }
  header.app-header { display: flex; justify-content: space-between; align-items: center; gap: 1rem; flex-wrap: wrap; }
  header.app-header h1 { margin: 0; font-size: 1.4rem; }
  header.app-header .actions { display: flex; gap: 0.5rem; }
</style></head><body>
<div id="page-content">
  <header class="app-header">
    <h1>outpost admin</h1>
    <div id="header-actions" class="actions"><button id="outpost-signout" type="button">Sign out</button></div>
  </header>
  <main id="host-main">Outpost services</main>
</div>
</body></html>`))
	}))

	// Loom-shaped upstream with strict CSP (no unsafe-inline styles, no inline scripts).
	_, loomPort := startUpstream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/loom.css" {
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
			_, _ = w.Write([]byte(`#loom-bar{display:flex;justify-content:space-between;align-items:center;padding:12px 16px}`))
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'none'")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>Loom</title><link rel="stylesheet" href="loom.css"></head><body>
<header id="loom-bar">
  <span>Loom</span>
  <button id="loom-action" type="button">New repo</button>
</header>
<main>Repositories</main>
</body></html>`))
	}))

	// Generic proxied app upstream (Viewer).
	_, viewerPort := startUpstream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>Viewer</title></head><body>
<header><h1 style="margin:0">Viewer</h1><button id="viewer-action" type="button">Share</button></header>
<main>Document preview</main>
</body></html>`))
	}))

	feed := newFakeTodayFeed(t, `<!doctype html><html><head><meta charset="utf-8"><title>Brief</title></head><body><main><h1>Brief</h1><p>Brief feed</p></main></body></html>`)
	tasksSrc := newNotesSource(t)
	formDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(formDir, "index.html"), []byte(`<!doctype html><html><head><meta charset="utf-8"><title>Form</title></head><body><main><h1>Form</h1><button id="form-submit" type="button">Submit</button></main></body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}

	makePanels := func() []Panel {
		panels := stockPanels()
		for i := range panels {
			switch panels[i].Name {
			case "host":
				panels[i].ProxyHost = "127.0.0.1"
				panels[i].Port = outpostPort
				panels[i].Available = true
				panels[i].hostAdmin = false
			case "loom":
				panels[i].ProxyHost = "127.0.0.1"
				panels[i].Port = loomPort
				panels[i].Available = true
			}
		}
		return append(panels,
			Panel{Name: "today", Label: "Brief", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true, Source: "registered"},
			Panel{Name: "tasks", Label: "Tasks", Path: "/tasks/", Mode: atlas.WebInProcess, ShapedSource: tasksSrc, Available: true, Source: "registered"},
			Panel{Name: "form", Label: "Form", Path: "/form/", Mode: atlas.WebInProcess, SiteSource: formDir, Available: true, Source: "registered"},
			Panel{Name: "viewer", Label: "Viewer", Path: "/viewer/", Mode: atlas.WebProxy, Port: viewerPort, Available: true, Source: "registered"},
		)
	}

	const checkWayBackJS = `(() => {
		const isVisible = el => {
			if (!el) return false;
			const cs = getComputedStyle(el);
			if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity) === 0) return false;
			const r = el.getBoundingClientRect();
			return r.width >= 24 && r.height >= 24;
		};
		const cands = [...new Set([...document.querySelectorAll('#all-apps-btn, a[title="All apps"][aria-label="Back to all apps"]')])].filter(isVisible);
		if (cands.length === 0) return JSON.stringify({ok: false, reason: 'missing', path: location.pathname});
		if (cands.length > 1) return JSON.stringify({ok: false, reason: 'duplicate:' + cands.length, path: location.pathname});
		const btn = cands[0];
		const br = btn.getBoundingClientRect();
		const topRight = br.top >= 0 && br.top <= 64 && br.left >= innerWidth / 2 && br.right <= innerWidth + 1 && (innerWidth - br.right) <= 120;
		const hits = [];
		for (const el of document.querySelectorAll('button, a, input, select, summary, [role="button"]')) {
			if (el === btn || el.contains(btn) || btn.contains(el)) continue;
			const r = el.getBoundingClientRect();
			if (r.width === 0 || r.height === 0) continue;
			const cx = r.left + r.width / 2, cy = r.top + r.height / 2;
			if (cx < 0 || cy < 0 || cx > innerWidth || cy > innerHeight) continue;
			const top = document.elementFromPoint(cx, cy);
			if (top === btn || btn.contains(top)) {
				hits.push({tag: el.tagName, id: el.id, cls: String(el.className).slice(0, 30)});
			}
		}
		return JSON.stringify({
			ok: topRight && hits.length === 0,
			topRight,
			hits,
			path: location.pathname,
			href: btn.getAttribute('href'),
			pathname: btn.pathname,
			box: {l: Math.round(br.left), t: Math.round(br.top), r: Math.round(br.right), b: Math.round(br.bottom)},
			w: innerWidth,
		});
	})()`

	const clickWayBackJS = `(() => {
		const isVisible = el => {
			if (!el) return false;
			const cs = getComputedStyle(el);
			if (cs.display === 'none' || cs.visibility === 'hidden') return false;
			const r = el.getBoundingClientRect();
			return r.width >= 24 && r.height >= 24;
		};
		const btn = [...document.querySelectorAll('#all-apps-btn, a[title="All apps"][aria-label="Back to all apps"]')].find(isVisible);
		if (!btn) return false;
		btn.click();
		return true;
	})()`

	runSuite := func(t *testing.T, label, prefix string, width, height int64, mobile bool) {
		t.Helper()
		panels := makePanels()
		var wrap func(http.Handler) http.Handler
		if prefix != "" {
			wrap = cloudFront(prefix)
		}
		lookPath := filepath.Join(t.TempDir(), "ui.json")
		base, ctx, errs := domEnvWrapped(t, Options{
			Panels:        panels,
			Scope:         t.TempDir(),
			LookStorePath: lookPath,
			Shape:         ShapeOptions{Home: t.TempDir(), WorkRoot: t.TempDir()},
		}, wrap)

		appsPath := prefix + "/"
		if err := chromedp.Run(ctx, emulation.SetDeviceMetricsOverride(width, height, 1, mobile)); err != nil {
			t.Fatalf("%s viewport: %v", label, err)
		}

		for _, p := range panels {
			if !p.Available {
				continue
			}
			// Standalone terminal is intentionally refused over hosted/cloud prefix.
			if prefix != "" && p.Name == "terminal" {
				continue
			}
			tileSel := fmt.Sprintf(`a.tile[data-app=%q]`, p.Name)
			wait := 900 * time.Millisecond
			if p.Name == "meet" || p.Name == "files" {
				wait = 2200 * time.Millisecond
			}
			var checkJSON string
			var clicked bool
			var landedPath string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(base+appsPath),
				chromedp.Poll(fmt.Sprintf(`!document.querySelector('.badge.pending') && !!document.querySelector(%q)`, tileSel), nil),
				chromedp.Evaluate(fmt.Sprintf(`document.querySelector(%q).click()`, tileSel), nil),
				chromedp.Sleep(wait),
				chromedp.Evaluate(checkWayBackJS, &checkJSON),
			); err != nil {
				t.Fatalf("%s tile %s open: %v", label, p.Name, err)
			}
			if !strings.Contains(checkJSON, `"ok":true`) {
				t.Errorf("%s tile %s (%s): way-back check failed: %s", label, p.Name, p.Path, checkJSON)
				continue
			}
			if !strings.Contains(checkJSON, fmt.Sprintf(`"pathname":%q`, appsPath)) {
				t.Errorf("%s tile %s: way-back link does not target %q: %s", label, p.Name, appsPath, checkJSON)
			}
			if err := chromedp.Run(ctx,
				chromedp.Evaluate(clickWayBackJS, &clicked),
				chromedp.WaitVisible(`#grid-host`, chromedp.ByQuery),
				chromedp.Evaluate(`location.pathname`, &landedPath),
			); err != nil {
				t.Fatalf("%s tile %s click back: %v", label, p.Name, err)
			}
			if !clicked || landedPath != appsPath {
				t.Errorf("%s tile %s: clicked=%v landed=%q, want %q", label, p.Name, clicked, landedPath, appsPath)
			}
		}

		// Plain desktop pass also verifies new-tab omission and standalone outpost omission.
		if prefix == "" && !mobile {
			if err := os.WriteFile(lookPath, []byte(`{"schema_version":"bashy-console-look-v1","open_apps":"new-tab"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, page := range []string{"/host/", "/files/", "/loom/", "/meet/", "/tasks/", "/form/", "/viewer/", "/term/"} {
				var out string
				wait := 500 * time.Millisecond
				if page == "/meet/" || page == "/files/" {
					wait = 1800 * time.Millisecond
				}
				if err := chromedp.Run(ctx,
					chromedp.Navigate(base+page),
					chromedp.Sleep(wait),
					chromedp.Evaluate(checkWayBackJS, &out),
				); err != nil {
					t.Fatalf("new-tab %s: %v", page, err)
				}
				if !strings.Contains(out, `"reason":"missing"`) {
					t.Errorf("new-tab %s: expected no visible way-back button, got %s", page, out)
				}
			}
			for _, page := range []string{"/today/", "/sprint/", "/team/"} {
				var out string
				if err := chromedp.Run(ctx,
					chromedp.Navigate(base+page),
					chromedp.Sleep(500*time.Millisecond),
					chromedp.Evaluate(checkWayBackJS, &out),
				); err != nil {
					t.Fatalf("new-tab keep %s: %v", page, err)
				}
				if !strings.Contains(out, `"ok":true`) {
					t.Errorf("new-tab %s: must keep way-back button, got %s", page, out)
				}
			}
			// Standalone outpost admin on its own port shows no way-back button.
			var alone string
			if err := chromedp.Run(ctx,
				chromedp.Navigate(outpostSrv.URL+"/"),
				chromedp.Sleep(300*time.Millisecond),
				chromedp.Evaluate(checkWayBackJS, &alone),
			); err != nil {
				t.Fatalf("standalone outpost: %v", err)
			}
			if !strings.Contains(alone, `"reason":"missing"`) {
				t.Errorf("standalone outpost on its own port must not show a way-back button: %s", alone)
			}
		}

		assertNoJSErrors(t, label, errs())
	}

	t.Run("plain", func(t *testing.T) {
		runSuite(t, "plain", "", 1280, 800, false)
	})
	t.Run("prefixed", func(t *testing.T) {
		runSuite(t, "prefixed", "/matrix/h/laptop/app/console", 1280, 800, false)
	})
	t.Run("phone390", func(t *testing.T) {
		runSuite(t, "phone390", "", 390, 844, true)
	})
}
