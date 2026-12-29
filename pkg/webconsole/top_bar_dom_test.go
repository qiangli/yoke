// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// Needs you and the stats are at the top of every page, each with a setting on
// Apps. With Needs you hidden, a bell shows what waits, and only then.
func TestTopBarNeedsAndStats(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	open := "2"
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Mode: atlas.WebInProcess},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/sprint/needs" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"count":9,"severity":"red","approvals":` + open + `,"newest_approval":{"id":"a","title":"Merge it?"}}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	run := func(what string, a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	is := func(what, js string) {
		t.Helper()
		var got bool
		if err := chromedp.Run(ctx, chromedp.PollFunction(`()=>!!(`+js+`)`, &got, chromedp.WithPollingTimeout(8*time.Second))); err != nil {
			t.Errorf("%s: not so: %s", what, js)
		}
	}
	shot := func(name string) {
		var buf []byte
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" && chromedp.Run(ctx, chromedp.CaptureScreenshot(&buf)) == nil {
			_ = os.WriteFile(filepath.Join(dir, "top-"+name+".png"), buf, 0o644)
		}
	}
	const inFrame = `(s=>!!document.querySelector('#today-app-frame')?.contentDocument?.querySelector(s)?.getClientRects().length)`
	const seen = `(s=>!!document.querySelector(s)?.getClientRects().length)`
	run("size", chromedp.EmulateViewport(1280, 800))
	for _, page := range []string{"/", "/team/"} {
		run(page, chromedp.Navigate(base+page))
		is(page, seen+`('#top-needs')&&document.querySelector('#top-needs').innerText.includes('2 open requests')&&document.querySelectorAll('#top-stats .pulse-tile:not(.pulse-unknown)').length>0&&!`+seen+`('#needs-btn')`)
	}
	run("settings", chromedp.Navigate(base+"/"), chromedp.Click("#settings-btn", chromedp.ByQuery),
		chromedp.Click("#top-toggles label:nth-child(1) .switch", chromedp.ByQuery), chromedp.Click("#top-toggles label:nth-child(2) .switch", chromedp.ByQuery),
		chromedp.Click(`#settings button[value="close"]`, chromedp.ByQuery))
	is("Apps with both off", seen+`('#needs-btn')&&document.querySelector('#needs-btn').innerText.trim()==='2'&&!`+seen+`('#top-strip')`)
	shot("bell")
	for _, page := range []string{"/today/", "/team/", "/sprint/"} {
		run(page, chromedp.Navigate(base+page))
		is(page, seen+`('#needs-btn')&&![...document.querySelectorAll('#today-needs,#today-status,#top-needs,#top-stats,#bd-needs-box,#bd-page>bashy-stats')].some(e=>e.getClientRects().length)`)
	}
	run("open the list", chromedp.Click("#needs-btn", chromedp.ByQuery))
	is("the list", seen+`('#bd-plan')`)
	run("chat only", chromedp.Evaluate(`localStorage.setItem('bashy.apps.config','{"v":2}')`, nil), chromedp.Navigate(base+"/today/"))
	is("no bell beside the list", `!`+seen+`('#needs-btn')&&document.querySelector('#today-needs').compareDocumentPosition(document.querySelector('#today-status'))===4`)
	run("close the page", chromedp.Evaluate(`document.body.classList.add('tc-chat-only');document.dispatchEvent(new Event('bashy-panes'))`, nil))
	is("bell with the page closed", seen+`('#needs-btn')`)
	run("beside", chromedp.Navigate(base+"/today/"), chromedp.Click(`#today-nav a[href="sprint/"]`, chromedp.ByQuery))
	is("Sprint beside the chat has no second Needs you", inFrame+`('#bd-page > bashy-stats')&&!`+inFrame+`('#bd-needs-box')`)
	run("both off", chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('bashy.apps.config','{"v":2,"showNeeds":false,"showStats":false}')`, nil))
	open = "0"
	run("nothing waits", chromedp.Navigate(base+"/team/"), chromedp.Sleep(500*time.Millisecond))
	is("no bell", `!`+seen+`('#needs-btn')`)
	run("on again", chromedp.Evaluate(`localStorage.setItem('bashy.apps.config','{"v":2}')`, nil), chromedp.Navigate(base+"/"))
	is("quiet box", seen+`('#top-needs')&&document.querySelector('#top-needs').dataset.severity==='none'`)
	run("settle", chromedp.Sleep(400*time.Millisecond))
	shot("apps")
	run("team", chromedp.Navigate(base+"/team/"), chromedp.Sleep(400*time.Millisecond))
	shot("team")
	assertNoJSErrors(t, "top bar", errs())
}
