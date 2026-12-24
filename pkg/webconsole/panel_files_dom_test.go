//go:build verifydom

package webconsole

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func TestDOMFilesAppsButtonNoOverlap(t *testing.T) {
	outDir := os.Getenv("FILES_SCREENSHOT_DIR")
	if outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	base, ctx, errs := domEnv(t, Options{})

	checkOverlap := `(() => {
		const btn = document.querySelector(".apps-button");
		if (!btn) return "MISSING_APPS_BUTTON";
		const br = btn.getBoundingClientRect();
		const controls = [...document.querySelectorAll("button, a, input, select, textarea, [role=button], [role=slider]")];
		const hits = [];
		for (const el of controls) {
			if (el === btn || el.contains(btn) || btn.contains(el)) continue;
			const r = el.getBoundingClientRect();
			if (r.width === 0 || r.height === 0) continue;
			const cx = r.left + r.width / 2;
			const cy = r.top + r.height / 2;
			if (cx < 0 || cy < 0 || cx > window.innerWidth || cy > window.innerHeight) continue;
			const top = document.elementFromPoint(cx, cy);
			if (top === btn || btn.contains(top)) {
				hits.push({tag: el.tagName, cls: el.className, x: Math.round(cx), y: Math.round(cy)});
			}
		}
		return JSON.stringify({btn: {l: Math.round(br.left), t: Math.round(br.top), r: Math.round(br.right), b: Math.round(br.bottom)}, controlCount: controls.length, hits});
	})()`

	for _, vp := range []struct {
		name string
		w, h int64
	}{
		{"desktop", 1280, 800},
		{"phone", 390, 844},
	} {
		var overlap string
		var png []byte
		actions := []chromedp.Action{
			emulation.SetDeviceMetricsOverride(vp.w, vp.h, 1, vp.name == "phone"),
			chromedp.Navigate(base + "/files/"),
			chromedp.Sleep(2500 * time.Millisecond),
			chromedp.Evaluate(checkOverlap, &overlap),
		}
		if outDir != "" {
			actions = append(actions, chromedp.CaptureScreenshot(&png))
		}
		if err := chromedp.Run(ctx, actions...); err != nil {
			t.Fatalf("%s: %v", vp.name, err)
		}
		if outDir != "" {
			p := filepath.Join(outDir, vp.name+"-final.png")
			if err := os.WriteFile(p, png, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s overlap=%s", vp.name, overlap)
		if overlap == "MISSING_APPS_BUTTON" {
			t.Fatalf("%s: missing .apps-button", vp.name)
		}
		if !strings.Contains(overlap, `"hits":[]`) {
			t.Fatalf("%s: .apps-button overlaps a control: %s", vp.name, overlap)
		}
	}
	assertNoJSErrors(t, "files apps button overlap", errs())
}
