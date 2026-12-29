// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// An agent's answer is drawn with its lists, bold words, headings and code.
// It stays text: HTML in it is shown, never run. The person's own words stay
// as typed.
func TestTodayChatAnswerShapes(t *testing.T) {
	const answer = "**What changed**\nTwo things:\n\n- **Needs you** is green\n- Team page:\n  - open choice stays\n  - icon `team.html`\n    goes on here\n\n1. First\n\n2. Second with [docs](https://example.org/a)\n\n## Next\nCost is 2 * 3 * 4.\n\n```\n- not a list\n  <b>kept</b>\n```\n<img src=x onerror=\"window.hacked=1\"> - done\n\n[bad](javascript:window.hacked=1) ![pic](https://example.org/p.png)\n\n|A|B|\n|-|-|\n|1|**2**|"
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				json.NewEncoder(w).Encode(map[string]any{"seats": []any{
					map[string]any{"id": "manager:1", "agent_key": "one", "name": "Ada", "live": true},
				}, "messages": []map[string]string{
					{"role": "owner", "agent_key": "one", "text": "- **my** words"},
					{"role": "agent", "agent_key": "one", "text": answer}}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	var own, html string
	var hacked bool
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(1200, 1000), chromedp.Navigate(base+"/today/"), seeChat("What changed"),
		chromedp.Evaluate(`document.querySelector('.tc-owner').innerHTML`, &own),
		chromedp.Evaluate(`document.querySelector('.tc-msg:not(.tc-owner)').innerHTML`, &html),
		chromedp.Evaluate(`!!window.hacked`, &hacked)); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
		var buf []byte
		if chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf)) == nil {
			_ = os.WriteFile(filepath.Join(dir, "answer.png"), buf, 0o644)
		}
	}
	if own != "- **my** words" {
		t.Errorf("own words = %q", own)
	}
	html = strings.Join(strings.Fields(html), " ")
	for _, want := range []string{
		"<p><strong>What changed</strong><br> Two things:</p> <ul> <li><strong>Needs you</strong> is green</li>",
		"<li>Team page: <ul> <li>open choice stays</li> <li>icon <code>team.html</code><br> goes on here</li> </ul> </li> </ul>",
		`<ol> <li> <p>First</p> </li> <li> <p>Second with <a href="https://example.org/a" target="_blank" rel="noopener noreferrer">docs (https://example.org/a)</a></p> </li> </ol>`,
		"<h2>Next</h2> <p>Cost is 2 * 3 * 4.</p>",
		"<pre><code>- not a list &lt;b&gt;kept&lt;/b&gt; </code></pre>",
		`<p>&lt;img src=x onerror="window.hacked=1"&gt; - done</p>`,
		"[bad](javascript:window.hacked=1)", "<td>1</td> <td><strong>2</strong></td>",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("answer lacks %s\n got %s", want, html)
		}
	}
	if strings.Contains(html, "<img") {
		t.Errorf("an answer loads a picture: %s", html)
	}
	if hacked {
		t.Error("HTML in an answer ran")
	}
	assertNoJSErrors(t, "answer", errs())
}
