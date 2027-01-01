//go:build verifydom

package webconsole

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	shapeverify "github.com/qiangli/yoke/pkg/shape/verify"
)

// Both pages that offer Approve show the command as text, and offer Verify in
// its place while no record names it.
func TestDOMApproveShowsAddedBuildCommand(t *testing.T) {
	long := hostileBuild + " " + strings.Repeat("x", 300)
	base, ctx, errs := domEnv(t, buildOptions(t, long))
	line := shapeverify.BuildLine(long)
	if !strings.HasPrefix(line, hostileLine) || !strings.HasSuffix(line, "(cut)") {
		t.Fatalf("line = %q", line)
	}
	until := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			var ok bool
			if err := chromedp.Run(ctx, chromedp.Evaluate(expr, &ok)); err != nil {
				t.Fatal(err)
			}
			if ok {
				return
			}
			if time.Now().After(deadline) {
				var text string
				_ = chromedp.Run(ctx, chromedp.Evaluate(`document.body.innerText`, &text))
				t.Fatalf("never true: %s\n%s", expr, text)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	var id string
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/shape/notes/"), chromedp.WaitVisible(`#shape-list`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`fetch(new URL('api/shape/notes/candidates', document.baseURI),
		{method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({request: 'add a build', page: '/'})})
		.then((r) => r.json()).then((c) => { window.__id = c.id; }); true`, nil)); err != nil {
		t.Fatal(err)
	}
	until(`!!window.__id`)
	if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__id`, &id)); err != nil {
		t.Fatal(err)
	}
	ready := `fetch(new URL('api/shape/notes/candidates/` + id + `', document.baseURI)).then((r) => r.json()).then((c) => c.status === 'ready')`
	deadline := time.Now().Add(20 * time.Second)
	for ok := false; !ok; time.Sleep(100 * time.Millisecond) {
		if err := chromedp.Run(ctx, chromedp.Evaluate(ready, &ok, awaitPromise)); err != nil || time.Now().After(deadline) {
			t.Fatalf("the candidate never became ready: %v", err)
		}
	}

	buttons := func(scope string) string {
		return `[...document.querySelectorAll('` + scope + ` button')].filter((b) => b.getClientRects().length).map((b) => b.textContent)`
	}
	review := base + "/shape/notes/preview/" + id + "/"
	// Unverified: neither page offers Approve, both say why.
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/shape/notes/")); err != nil {
		t.Fatal(err)
	}
	until(`document.querySelector('#shape-list').textContent.includes('no verification record')`)
	until(`((b) => b.includes('Verify') && !b.includes('Approve'))(` + buttons("#shape-list") + `)`)
	if err := chromedp.Run(ctx, chromedp.Navigate(review)); err != nil {
		t.Fatal(err)
	}
	until(`(document.querySelector('[data-bgn-build]') || {textContent: ''}).textContent.includes('no verification record')`)
	until(`((b) => b.includes('Verify') && !b.includes('Approve'))(` + buttons("[data-bgn-review]") + `)`)

	// Verify from the review bar: the line, as text, and Approve.
	if err := chromedp.Run(ctx, chromedp.Evaluate(`[...document.querySelectorAll('[data-bgn-review] button')].find((b) => b.textContent === 'Verify').click(); true`, nil)); err != nil {
		t.Fatal(err)
	}
	until(`document.querySelector('[data-bgn-build]').textContent === ` + quoted(line))
	until(`((b) => b.includes('Approve') && !b.includes('Verify'))(` + buttons("[data-bgn-review]") + `)`)
	until(`!document.querySelector('[data-bgn-build] img') && window.__pwned === undefined`)
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/shape/notes/")); err != nil {
		t.Fatal(err)
	}
	until(`[...document.querySelectorAll('.shape-build')].some((n) => n.textContent === ` + quoted(line) + `)`)
	until(`((b) => b.includes('Approve') && !b.includes('Verify'))(` + buttons("#shape-list") + `)`)
	until(`!document.querySelector('#shape-list img') && window.__pwned === undefined`)
	assertNoJSErrors(t, "build line", errs())
}
