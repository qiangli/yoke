// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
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
		// Asked again and again: a page that is changing cannot answer.
		var got bool
		for end := time.Now().Add(8 * time.Second); !got && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			_ = chromedp.Run(ctx, chromedp.Evaluate(`!!(`+js+`)`, &got))
		}
		if !got {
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
		is(page+" count in the box", `(()=>{const b=document.querySelector('#top-needs').getBoundingClientRect(),c=document.querySelector('#top-needs .count').getBoundingClientRect();return c.width>0&&c.left>b.left&&c.right<b.right&&c.top>b.top&&c.bottom<b.bottom})()`)
		shot("waiting" + strings.TrimSuffix(strings.ReplaceAll(page, "/", "-"), "-"))
		is(page, seen+`('#top-needs')&&document.querySelector('#top-needs').innerText.includes('2 open requests')&&document.querySelectorAll('#top-stats .pulse-tile:not(.pulse-unknown)').length>0&&!`+seen+`('#needs-btn')`)
	}
	run("settings", chromedp.Navigate(base+"/"), chromedp.Click("#settings-btn", chromedp.ByQuery),
		chromedp.Click("#top-toggles label:nth-child(1) .switch", chromedp.ByQuery), chromedp.Click("#top-toggles label:nth-child(2) .switch", chromedp.ByQuery),
		chromedp.Click(`#settings button[value="close"]`, chromedp.ByQuery))
	is("Apps with both off", seen+`('#needs-btn')&&document.querySelector('#needs-btn').innerText.trim()==='2'&&!`+seen+`('#top-strip')`)
	shot("bell")
	for _, page := range []string{"/today/", "/team/", "/sprint/"} {
		run(page, chromedp.Navigate(base+page))
		is(page, seen+`('#needs-btn')&&![...document.querySelectorAll('#today-needs,#today-status,#top-needs,#top-stats,#bd-needs-box')].some(e=>e.getClientRects().length)`)
	}
	run("open the list", chromedp.Click("#needs-btn", chromedp.ByQuery))
	is("the list", seen+`('#bd-plan')`)
	run("Today", chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('bashy.apps.config','{"v":2}')`, nil), chromedp.Navigate(base+"/today/"))
	is("no bell beside the list", `!`+seen+`('#needs-btn')&&document.querySelector('#today-needs').compareDocumentPosition(document.querySelector('#today-status'))===4`)
	needs := chromedp.Tasks{chromedp.Click("#look-menu summary", chromedp.ByQuery), chromedp.Click("[data-look=showNeeds]", chromedp.ByQuery), chromedp.Click("#look-menu summary", chromedp.ByQuery)}
	switches := func(where string) {
		t.Helper()
		is("the list above the chat, "+where, seen+`('#today-needs')&&!`+seen+`('#needs-btn')&&!`+seen+`('#today-feed-pane')`)
		run("off, "+where, needs)
		is("off, "+where, `!`+seen+`('#today-needs')&&`+seen+`('#needs-btn')`)
		run("on, "+where, needs)
		is("on again, "+where, seen+`('#today-needs')&&!`+seen+`('#needs-btn')`)
	}
	waiting := chromedp.Evaluate(`document.querySelector('#today-needs').hidden=false`, nil)
	run("chat only", chromedp.Click("#today-chat-hide-page", chromedp.ByQuery), waiting)
	switches("computer")
	// On a phone the chat icon opens the chat with that page; then the page is closed.
	// The page first scrolls to the chat, so the button must stand still.
	run("phone", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/team/"), chromedp.Click("#chat-btn", chromedp.ByQuery),
		chromedp.WaitVisible("#today-chat-hide-page", chromedp.ByQuery), clickStill("#today-chat-hide-page"),
		chromedp.WaitVisible("#today-chat-reopen", chromedp.ByQuery), waiting)
	switches("phone")
	run("computer", chromedp.EmulateViewport(1280, 800), chromedp.WaitVisible("#today-chat-reopen", chromedp.ByQuery))
	run("the page again", chromedp.Click("#today-chat-reopen", chromedp.ByQuery))
	run("beside", chromedp.Navigate(base+"/today/"), chromedp.Click(`#today-nav a[href="sprint/"]`, chromedp.ByQuery))
	is("Sprint beside the chat has no second Needs you", inFrame+`('#bd-page > bashy-stats')&&!`+inFrame+`('#bd-needs-box')`)
	// Every page has the same frame: the bar and the content start at the same
	// place and have the same width, and Needs you comes back wherever it is
	// turned on, also when nothing waits.
	open = "0"
	run("wide frame", chromedp.EmulateViewport(1600, 900))
	toggle := chromedp.Tasks{chromedp.Click("#look-menu summary", chromedp.ByQuery), chromedp.Click("[data-look=showNeeds]", chromedp.ByQuery), chromedp.Click("#look-menu summary", chromedp.ByQuery)}
	same := func(page, bar, content string) {
		t.Helper()
		run(page, chromedp.Navigate(base+page))
		is(page+" frame", `(()=>{const b=document.querySelector('`+bar+`').getBoundingClientRect(),c=document.querySelector('`+content+`').getBoundingClientRect(),n=Math.round;return n(b.x)===104&&n(b.width)===1392&&n(b.y)===84&&n(c.x)===104&&n(c.width)===1392})()`)
		if page != "/" {
			shot("frame-" + page[1:len(page)-1])
		}
	}
	same("/", "#top-needs", "#view")
	same("/sprint/", "#bd-needs-box", "#bd-body")
	run("off on Sprint", toggle)
	is("off on Sprint", `!`+seen+`('#bd-needs-box')`)
	for page, box := range map[string]string{"/today/": "#top-needs", "/team/": "#top-needs", "/sprint/": "#bd-needs-box"} {
		run(page, chromedp.Navigate(base+page))
		is(page+" still off", `!`+seen+`('`+box+`')&&!document.querySelector('[data-look=showNeeds]').checked`)
		run(page+" on", toggle)
		is(page+" on", seen+`('`+box+`')`)
		run(page+" off", toggle)
	}
	run("on", toggle)
	same("/today/", "#top-needs", "#today-layout")
	same("/team/", "#top-needs", "#team-page")
	for _, w := range []int64{390, 760} {
		at := map[string]bool{}
		run("narrow", chromedp.EmulateViewport(w, 844))
		for _, page := range []string{"/", "/today/", "/sprint/", "/team/"} {
			var got string
			run(page, chromedp.Navigate(base+page), chromedp.Evaluate(`(b=>[b.x,b.width,b.y-document.querySelector('#bar').getBoundingClientRect().bottom].map(Math.round).join())(document.querySelector('#top-needs,#bd-needs-box').getBoundingClientRect())`, &got))
			at[got] = true
		}
		if len(at) != 1 {
			t.Errorf("%d pixels wide: the bar stands at %v", w, at)
		}
	}
	run("wide", chromedp.EmulateViewport(1600, 900))
	run("a request on Today", chromedp.Navigate(base+"/today/"), chromedp.Evaluate(`document.querySelector('#today-needs').hidden=false`, nil))
	is("the list stands for the box", `!`+seen+`('#top-needs')`)
	open = "2"

	// The settings icon is on every page; the chat icon opens the chat with this
	// page beside it, also when the chat was closed.
	run("settings icon", chromedp.EmulateViewport(1440, 900), chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('today.layout.local','{"percent":57,"closed":"chat"}')`, nil), chromedp.Navigate(base+"/team/"),
		chromedp.Click("#look-menu summary", chromedp.ByQuery), chromedp.Click(`[data-look=showStats]`, chromedp.ByQuery))
	is("stats off, Needs you on", `!`+seen+`('#top-stats')&&`+seen+`('#top-needs')&&JSON.parse(localStorage.getItem('bashy.apps.config')).showStats===false`)
	shot("menu")
	run("chat icon", chromedp.Click("#chat-btn", chromedp.ByQuery))
	is("Team beside the open chat", `location.pathname==='/today/'&&`+seen+`('#today-chat-card')&&!`+seen+`('#chat-btn')&&`+inFrame+`('#team-page')`)
	run("page side closed", chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('today.layout.local','{"percent":57,"closed":"page"}')`, nil), chromedp.Navigate(base+"/sprint/"), chromedp.Click("#chat-btn", chromedp.ByQuery))
	is("Sprint beside the chat again", `location.pathname==='/today/'&&`+seen+`('#today-chat-card')&&`+inFrame+`('#bd-page')`)
	run("phone chat", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/team/"), chromedp.Click("#chat-btn", chromedp.ByQuery))
	// A phone does what a large screen does; one part stands above the other.
	const inView = `(s=>{const b=document.querySelector(s).getBoundingClientRect(),top=document.querySelector('#bar').getBoundingClientRect().bottom;return b.top>=top&&b.top<innerHeight/2})`
	is("Team and the chat on a phone, the chat in view", `location.pathname==='/today/'&&`+seen+`('#today-chat-card')&&`+inFrame+`('#team-page')&&`+inView+`('#today-chat-card')`)
	shot("phone-chat")
	run("chat off on a phone", chromedp.Click("#today-chat-hide", chromedp.ByQuery))
	is("Team alone", `!`+seen+`('#today-chat-card')&&`+inFrame+`('#team-page')&&`+seen+`('#chat-btn')&&`+inView+`('.tc-edge')`)
	shot("phone-chat-off")
	run("chat on again", chromedp.Click("#chat-btn", chromedp.ByQuery))
	is("the chat is back in view", inFrame+`('#team-page')&&`+inView+`('#today-chat-card')`)
	run("Sprint by its link", chromedp.Click(`#today-nav a[href="sprint/"]`, chromedp.ByQuery))
	is("Sprint above the chat, in view", `location.pathname==='/today/'&&`+seen+`('#today-chat-card')&&`+inFrame+`('#bd-page')&&`+inView+`('.tc-edge')`)
	run("wide again", chromedp.EmulateViewport(1440, 900), chromedp.Evaluate(`sessionStorage.clear();localStorage.removeItem('today.layout.local')`, nil))
	run("all settings", chromedp.Click("#look-menu summary", chromedp.ByQuery), chromedp.Click(`#look-menu a`, chromedp.ByQuery))
	is("the Settings of Apps", `location.pathname==='/'&&document.querySelector('#settings').open&&!location.hash`)
	run("phone", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/team/"), chromedp.Sleep(400*time.Millisecond))
	is("the header fits a phone", `document.querySelector('#bar').scrollWidth<=innerWidth&&['#chat-btn','#look-menu','#all-apps-btn'].every(s=>document.querySelector(s).getBoundingClientRect().right<=innerWidth)`)
	shot("phone")
	run("wide", chromedp.EmulateViewport(1280, 800))
	run("both off", chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('bashy.apps.config','{"v":2,"showNeeds":false,"showStats":false}')`, nil))
	open = "0"
	run("nothing waits", chromedp.Navigate(base+"/team/"), chromedp.Sleep(500*time.Millisecond))
	is("no bell", `!`+seen+`('#needs-btn')`)
	run("on again", chromedp.Evaluate(`sessionStorage.clear();localStorage.setItem('bashy.apps.config','{"v":2}')`, nil), chromedp.Navigate(base+"/"))
	is("quiet box", seen+`('#top-needs')&&document.querySelector('#top-needs').dataset.severity==='none'`)
	run("settle", chromedp.Sleep(400*time.Millisecond))
	shot("apps")
	run("team", chromedp.Navigate(base+"/team/"), chromedp.Sleep(400*time.Millisecond))
	shot("team")
	assertNoJSErrors(t, "top bar", errs())
}

func TestAppsChatPanel(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"seats":[{"id":"manager:1","agent_key":"one","name":"Ada","live":true}],"messages":[{"role":"agent","agent_key":"one","text":"From Ada"}]}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	for _, width := range []int64{1280, 390} {
		wait := func(js string) chromedp.Action {
			return chromedp.Poll(js, nil, chromedp.WithPollingTimeout(5*time.Second))
		}
		if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+"/"),
			chromedp.Evaluate("sessionStorage.clear(); document.querySelector('#search').value='keep'; window.appsHere=true", nil),
			chromedp.Click("#chat-btn", chromedp.ByQuery),
			wait(`window.appsHere && location.pathname==='/' && document.querySelector('#today-chat-card')?.offsetWidth`),
			seeChat("From Ada"),
			wait(`(()=>{const panel=document.querySelector('#today-chat-card').getBoundingClientRect();return panel.top>=document.querySelector('#view').getBoundingClientRect().bottom-1 && panel.bottom<=innerHeight+1 && panel.top>=document.querySelector('#bar').getBoundingClientRect().bottom-1 && panel.right<=innerWidth})()`),
			chromedp.SendKeys("#today-chat-input", "draft", chromedp.ByQuery),
			chromedp.Click("#today-chat-hide", chromedp.ByQuery),
			wait(`!document.querySelector('#today-chat-card').offsetWidth && document.querySelector('#search').value==='keep'`),
			chromedp.Click("#chat-btn", chromedp.ByQuery),
			wait(`document.querySelectorAll('#today-chat-card').length===1 && document.querySelector('#today-chat-card').offsetWidth>0`),
			wait(`document.querySelector('#today-chat-input').value==='draft'`),
		); err != nil {
			t.Fatalf("Apps chat at %dpx: %v", width, err)
		}
	}
	assertNoJSErrors(t, "Apps chat", errs())
}
