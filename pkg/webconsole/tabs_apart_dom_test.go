//go:build verifydom

package webconsole

import (
	"context"
	"testing"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/qiangli/yoke/pkg/atlas"
)

// Pages open side by side in several tabs: what is turned on or off in one stays
// in that one, from page to page and after a reload. A new tab starts with the
// last choice made anywhere.
func TestTabsKeepTheirOwnView(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, first, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
	}}, nil)
	if err := chromedp.Run(first); err != nil { // the tab lives as long as this context
		t.Fatal(err)
	}
	run := func(tab context.Context, what string, a ...chromedp.Action) {
		t.Helper()
		c, stop := context.WithTimeout(tab, 10*time.Second)
		defer stop()
		if err := chromedp.Run(c, a...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	open := func(path string) context.Context {
		t.Helper()
		var id target.ID
		run(first, "new tab", chromedp.ActionFunc(func(ctx context.Context) (err error) {
			id, err = target.CreateTarget(base + path).WithNewWindow(true).WithBrowserContextID(chromedp.FromContext(first).BrowserContextID).Do(ctx)
			return err
		}))
		tab, done := chromedp.NewContext(first, chromedp.WithTargetID(id))
		t.Cleanup(done)
		if err := chromedp.Run(tab, chromedp.EmulateViewport(1200, 800)); err != nil {
			t.Fatal(err)
		}
		return tab
	}
	is := func(js string) chromedp.Action {
		return chromedp.Poll(`document.readyState==='complete'&&!!(`+js+`)`, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(6*time.Second))
	}
	// needs and stats as the body and the two switches say them.
	shows := func(needs, stats string) chromedp.Action {
		return is(`(c=>!c.contains('no-needs')===` + needs + `&&!c.contains('no-stats')===` + stats + `)(document.body.classList)&&document.querySelector('[data-look=showNeeds]').checked===` + needs + `&&document.querySelector('[data-look=showStats]').checked===` + stats)
	}
	flip := func(name string) chromedp.Action {
		return chromedp.Tasks{chromedp.Click("#look-menu summary", chromedp.ByQuery), chromedp.Click("[data-look="+name+"]", chromedp.ByQuery), chromedp.Click("#look-menu summary", chromedp.ByQuery)}
	}

	run(first, "team", chromedp.EmulateViewport(1200, 800), chromedp.Navigate(base+"/team/"), shows("true", "true"))
	second := open("/sprint/")
	run(second, "sprint", shows("true", "true"))
	run(first, "off in the first", flip("showNeeds"), shows("false", "true"))
	run(second, "off in the second", flip("showStats"), shows("true", "false"))
	run(first, "the first is as it was left", chromedp.Sleep(300*time.Millisecond), shows("false", "true"))
	run(second, "a reload keeps it", chromedp.Reload(), shows("true", "false"))
	run(first, "the next page keeps it", chromedp.Navigate(base+"/sprint/"), shows("false", "true"))
	run(open("/team/"), "a new tab has the last choices", shows("false", "false"))

	// Settings on Apps acts on its own tab too.
	run(first, "Settings", chromedp.Navigate(base+"/"), chromedp.Click("#settings-btn", chromedp.ByQuery), is(`!document.querySelector('#top-toggles input').checked`),
		chromedp.Click("#top-toggles label:nth-child(1) .switch", chromedp.ByQuery), is(`!document.body.classList.contains('no-needs')`))
	run(second, "the second is as it was left", shows("true", "false"))

	// Another setting saved here does not bring back an older choice: written
	// without the event a second tab would send, as when the click comes first.
	run(first, "a save on Apps", chromedp.Evaluate(`(()=>{const k='bashy.apps.config',c=JSON.parse(localStorage.getItem(k));localStorage.setItem(k,JSON.stringify({...c,showNeeds:false}));saveCfg({recentLimit:5})})()`, nil),
		is(`(c=>c.showNeeds===false&&c.recentLimit===5)(JSON.parse(localStorage.getItem('bashy.apps.config')))`))

	// The chat: closed in one tab, open in the other, also after a reload. The
	// page beside it follows its own tab.
	const chat = `document.querySelector('#today-chat-card').getClientRects().length>0`
	run(second, "chat in the second", chromedp.Navigate(base+"/today/"), is(chat))
	run(first, "chat closed in the first", chromedp.Navigate(base+"/today/"), is(chat), chromedp.Click("#today-chat-hide", chromedp.ByQuery), is(`!(`+chat+`)`))
	run(second, "still open in the second", chromedp.Reload(), is(chat))
	run(first, "still closed in the first", chromedp.Reload(), is(`document.querySelector('.tc-edge')&&!(`+chat+`)`))
	const inside = `document.querySelector('#today-app-frame')?.contentDocument?.body?.classList.contains('no-stats')`
	run(second, "Sprint beside the chat", chromedp.Click(`#today-nav a[href="sprint/"]`, chromedp.ByQuery), is(inside), flip("showStats"), is(inside+`===false`))
}
