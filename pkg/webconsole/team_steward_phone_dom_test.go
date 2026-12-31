//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestTeamPhoneEmptySteward(t *testing.T) {
	e := setupTeamRoles(t)
	// Feed the page its actual read-only phone rows without granting role edits.
	rows, err := teamChain("viewer", true)
	if err != nil {
		t.Fatal(err)
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/api/team") {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"chain": rows, "read_only": true, "members": []any{}})
			return
		}
		e.h.ServeHTTP(w, r)
	})
	ctx, base := teamBrowser(t, h, e.owner)
	var text string
	var hasEdit bool
	const selector = `.tm-row[data-role="steward"]`
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(390, 800), chromedp.Navigate(base+"/team/"),
		chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery),
		chromedp.WaitVisible(selector, chromedp.ByQuery),
		chromedp.Text(selector, &text, chromedp.ByQuery),
		chromedp.Evaluate(`!!document.querySelector('.tm-row[data-role="steward"] button')`, &hasEdit)); err != nil {
		t.Fatal(err)
	}
	if hasEdit || !strings.Contains(text, "Change this on your computer.") {
		t.Fatalf("empty phone row %q, edit button %v", text, hasEdit)
	}
}
