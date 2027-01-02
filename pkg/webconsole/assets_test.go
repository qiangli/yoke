package webconsole

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/treesitter"
)

var assetRe = regexp.MustCompile(`(?:src|href)="([^":?#][^":]*)"`)

var appLinkRe = regexp.MustCompile(`<a [^>]*data-app=[^>]*>`)

// Every asset a served page references must actually resolve.
//
// This exists because a page can look fine in the markup and still be broken:
// the launcher once shipped an app.js whose repaint entry point had been spliced
// out, and the only symptom was a blank card — no 404, no server error, nothing
// in the response to assert on. A missing or unreachable asset is the same class
// of silent failure, and it is cheap to rule out.
func TestServedPagesReferenceOnlyResolvableAssets(t *testing.T) {
	h := newTestHandler(t, Options{})

	// Every page the console serves at its own root, not just the launcher: a
	// standalone app page that referenced a script nobody shipped would render
	// its chrome and do nothing, with a 200 on every server-side check.
	for _, page := range []string{"/", "/term/", "/mb/", "/sprint/", "/inbox/"} {
		w := do(h, "GET", page, "127.0.0.1:5555", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", page, w.Code)
		}
		// A link to an app is no asset: the app may be stopped, and then says so.
		body := appLinkRe.ReplaceAllString(w.Body.String(), "")

		found := 0
		for _, m := range assetRe.FindAllStringSubmatch(body, -1) {
			ref := m[1]
			// Only local, relative asset paths; skip data: URIs, absolute URLs
			// and in-page anchors.
			if strings.HasPrefix(ref, "data:") || strings.Contains(ref, "://") ||
				strings.HasPrefix(ref, "#") || ref == "./" || ref == "./#settings" || ref == "/" {
				continue
			}
			found++
			got := do(h, "GET", "/"+strings.TrimPrefix(ref, "/"), "127.0.0.1:5555", nil)
			if got.Code != http.StatusOK {
				t.Errorf("%s references %q, which serves %d", page, ref, got.Code)
			}
		}
		if found == 0 {
			t.Errorf("%s referenced no local assets — the page is probably not what we think", page)
		}
	}
}

// The launcher's own script must define the repaint entry point it calls on
// load. Losing it is invisible from the server side: every asset still returns
// 200 and the page renders empty.
func TestLauncherScriptDefinesItsEntryPoint(t *testing.T) {
	h := newTestHandler(t, Options{})
	w := do(h, "GET", "/app.js", "127.0.0.1:5555", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("app.js = %d", w.Code)
	}
	js := w.Body.String()
	for _, fn := range []string{"function render(", "function renderHome(", "function tile(", "function refresh("} {
		if !strings.Contains(js, fn) {
			t.Errorf("app.js calls but does not define %q", strings.TrimSuffix(fn, "("))
		}
	}
}

// The launcher is a tracked, embedded artifact, so a bad merge can leave every
// HTTP check green while the browser refuses to execute any of it. Parse the
// exact bytes served to the browser and reject tree-sitter recovery nodes.
func TestLauncherScriptIsValidJavaScript(t *testing.T) {
	h := newTestHandler(t, Options{})
	for _, script := range consoleScripts {
		w := do(h, "GET", script, "127.0.0.1:5555", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d", script, w.Code)
		}
		tree, err := treesitter.NewParser().Parse(context.Background(), w.Body.Bytes(), "javascript")
		if err != nil {
			t.Fatalf("parse %s: %v", script, err)
		}
		if tree.Root == nil || tree.Root.HasError() {
			t.Errorf("%s contains invalid JavaScript syntax", script)
		}
	}
}

// consoleScripts is every script the console ships. Held in one place so the
// syntax check and the validator check cannot cover different subsets — the
// gap that lets an unparseable page slip through with a green suite.
var consoleScripts = []string{"/app.js", "/term.js", "/mb.js", "/chat_link.js", "/board.js", "/inbox.js", "/stats.js", "/page_links.js", "/facet.js", "/sprint.js", "/trip.js", "/dashboard.js"}

// Embedded assets must carry a validator.
//
// embed.FS reports a zero modtime, so an asset served without an ETag gives the
// browser nothing to revalidate against and it applies heuristic caching — the
// launcher kept running a previous build's script for an entire session, which
// made a fixed bug look unfixed.
func TestAssetsAreRevalidatable(t *testing.T) {
	h := newTestHandler(t, Options{})

	for _, asset := range append(append([]string{}, consoleScripts...), "/app.css", "/backgrounds.css") {
		w := do(h, "GET", asset, "127.0.0.1:5555", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d", asset, w.Code)
		}
		etag := w.Header().Get("ETag")
		if etag == "" {
			t.Errorf("%s has no ETag; a browser cannot tell a new build from the old one", asset)
			continue
		}
		if cc := w.Header().Get("Cache-Control"); cc == "" {
			t.Errorf("%s has no Cache-Control", asset)
		}
		// And the validator must actually work, or it is decoration.
		again := do(h, "GET", asset, "127.0.0.1:5555", http.Header{"If-None-Match": {etag}})
		if again.Code != http.StatusNotModified {
			t.Errorf("%s with If-None-Match returned %d, want 304", asset, again.Code)
		}
	}
}

// Sprint 636: the landing page lists Apps right under Recent, with Cloud and
// Neighborhood below it. The order is the order renderHome appends the
// sections, so it is checked on the exact script the browser receives.
func TestLauncherListsAppsUnderRecent(t *testing.T) {
	h := newTestHandler(t, Options{})
	w := do(h, "GET", "/app.js", "127.0.0.1:5555", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("app.js = %d", w.Code)
	}
	js := w.Body.String()
	start := strings.Index(js, "function renderHome(")
	if start < 0 {
		t.Fatal("app.js does not define renderHome")
	}
	body := js[start:]
	if end := strings.Index(body, "\n}\n"); end > 0 {
		body = body[:end]
	}
	marks := []string{`sectionEl("Recent"`, `sectionEl("Apps"`, `cloudSection()`, `neighborhoodSection()`}
	last := -1
	for _, m := range marks {
		at := strings.Index(body, m)
		if at < 0 {
			t.Fatalf("renderHome does not append %s", m)
		}
		if at < last {
			t.Errorf("renderHome appends %s before the section that should precede it; want Recent, Apps, Cloud, Neighborhood", m)
		}
		last = at
	}
}

// Gauge thresholds and derivations belong to the evaluator, even for the
// original five instruments. Account details still use the quota rows.
func TestStatsRendersGaugeRecords(t *testing.T) {
	h := newTestHandler(t, Options{})
	js := do(h, "GET", "/stats.js", "127.0.0.1:5555", nil).Body.String()
	for _, want := range []string{"board.gauges", "customElements.define('bashy-gauge'"} {
		if !strings.Contains(js, want) {
			t.Errorf("stats.js missing %q", want)
		}
	}
	for _, derived := range []string{"gauge('", "freePercent", "const high =", "active/capacity", "diskPressure", "board.resources", "board.utilization", "let fuel"} {
		if strings.Contains(js, derived) {
			t.Errorf("stats.js still derives a gauge with %q", derived)
		}
	}
}

// One image per stat (Sprint 968). A dial or a count carried a 16 px icon
// beside a second graphic, and renderSummary drew cpu, memory and disk again
// under the gauges that already show them. The browser test counts what is
// painted (stats_dom_test.go); this pins the bytes, so a restored icon or a
// restored summary cell is caught without a browser.
func TestStatsOneImagePerStat(t *testing.T) {
	h := newTestHandler(t, Options{})
	stats := do(h, "GET", "/stats.js", "127.0.0.1:5555", nil).Body.String()
	// The gauges end where the Needs-you box begins; it has a bold count of its own.
	if at := strings.Index(stats, "// bashy-needs:"); at > 0 {
		stats = stats[:at]
	}
	from, to := strings.Index(stats, "const icons = {"), strings.Index(stats, "function dial(")
	if from < 0 || to <= from {
		t.Fatal("stats.js has no icon table above dial()")
	}
	table := stats[from:to]
	// The two lights have no second graphic and keep their one icon.
	for _, light := range []string{"alarm:", "review:"} {
		if !strings.Contains(table, light) {
			t.Errorf("stats.js drops the %s icon: a light is its icon", light)
		}
	}
	// Every other cue is drawn by its own dial or figure: an icon beside it is
	// the second image.
	for _, key := range []string{"speed:", "revs:", "temperature:", "disk:", "fuel:", "decisions:", "ready:", "'flat-tire':", "odometer:"} {
		if strings.Contains(table, key) {
			t.Errorf("stats.js still keeps the %s icon beside the image that shows the number", key)
		}
	}
	for _, second := range []string{"el('b'", "title.append(icon"} {
		if strings.Contains(stats, second) {
			t.Errorf("stats.js still draws %q: a second figure next to the icon", second)
		}
	}

	board := do(h, "GET", "/board.js", "127.0.0.1:5555", nil).Body.String()
	from = strings.Index(board, "function renderSummary(")
	if from < 0 {
		t.Fatal("board.js does not define renderSummary")
	}
	summary := board[from:]
	if end := strings.Index(summary, "\n}\n"); end > 0 {
		summary = summary[:end]
	}
	for _, again := range []string{"d.resources", "host.cpu", "host.memory", "host.disks", `stat("cpu"`, `stat("memory"`, `stat("disk"`} {
		if strings.Contains(summary, again) {
			t.Errorf("#bd-summary still draws %s: the gauges above show it once", again)
		}
	}
	for _, kept := range []string{`stat("sprints"`, `stat("runs"`, `stat("needs steward"`, `stat("in flight"`, `stat("todos"`, `stat("median eta"`} {
		if !strings.Contains(summary, kept) {
			t.Errorf("#bd-summary lost its %s cell", kept)
		}
	}
}

func TestStewardPanelDetails(t *testing.T) {
	h := newTestHandler(t, Options{})
	for script, want := range map[string]string{"/agents.js": "row.age_seconds", "/dashboard.js": `"ready"`} {
		body := do(h, "GET", script, "127.0.0.1:5555", nil).Body.String()
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %s", script, want)
		}
	}
}
