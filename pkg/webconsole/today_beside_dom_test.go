//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// An app from the header opens beside the chat; the conversation goes on.
func TestTodayAppBesideChat(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				json.NewEncoder(w).Encode(map[string]any{"seats": []any{
					map[string]any{"id": "manager:1", "agent_key": "one", "name": "Ada", "live": true},
					map[string]any{"id": "manager:2", "agent_key": "two", "name": "Ben", "live": true},
				}, "messages": []map[string]string{{"role": "agent", "agent_key": "one", "text": "From Ada"}, {"role": "agent", "agent_key": "two", "text": "From Ben"}}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(6*time.Second))
	}
	run := func(what string, a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	shot := func(name string) {
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
			var buf []byte
			if err := chromedp.Run(ctx, chromedp.Sleep(500*time.Millisecond), chromedp.CaptureScreenshot(&buf)); err == nil {
				_ = os.WriteFile(filepath.Join(dir, name+".png"), buf, 0o644)
			}
		}
	}
	link := func(path string) string { return `#today-nav a[href="` + path + `"]` }
	const doc = `document.querySelector('#today-app-frame')?.contentDocument`
	shown := func(path string) chromedp.Action {
		return wait(`(d=>d?.location.pathname==='/` + path + `'&&['#bar','#app-foot'].every(s=>d.querySelector(s)&&getComputedStyle(d.querySelector(s)).display==='none')&&document.querySelector('#today-app-frame').offsetWidth>200)(` + doc + `)`)
	}
	kept := wait(`document.querySelector('#today-chat-input').value==='half a thought'&&window.samePage===true`)

	run("open", chromedp.EmulateViewport(1440, 900), chromedp.Navigate(base+"/today/"), seeChat("From Ada"), typeChat("half a thought"),
		chromedp.Evaluate(`window.samePage=true`, nil))
	run("sprint beside", chromedp.Click(link("sprint/"), chromedp.ByQuery), shown("sprint/"), kept,
		wait(`document.querySelector('.tc-edge .tc-title').textContent==='Sprint'&&document.querySelector('`+link("sprint/")+`').getAttribute('aria-current')==='page'&&!document.querySelector('`+link("today/")+`').hasAttribute('aria-current')`),
		wait(`!document.querySelector('#today-feed-frame').offsetWidth`))
	shot("beside-sprint")
	run("full and back", chromedp.Click("#today-chat-hide", chromedp.ByQuery), wait(`document.querySelector('#today-app-frame').offsetWidth>1200`))
	shot("sprint-full")
	run("chat again", chromedp.Click("#chat-btn", chromedp.ByQuery), shown("sprint/"), kept, wait(`!document.querySelector('#chat-btn').offsetWidth`))
	run("chat full", chromedp.Click("#today-chat-hide-page", chromedp.ByQuery), wait(`document.querySelector('#today-chat-reopen').textContent==='Show Sprint'`),
		// Choosing an app shows it, also when its side was closed.
		chromedp.Click(link("team/"), chromedp.ByQuery), shown("team/"), kept)
	shot("beside-team")
	run("reload", chromedp.Reload(), shown("team/"), seeChat("From Ada"))

	// A chat link inside the app opens in the chat, not a second Today in the pane.
	// It opens in place, also when the chat was closed.
	run("chat link", typeChat("for Ada"), chromedp.Evaluate(`window.samePage=true`, nil), chromedp.Click("#today-chat-hide", chromedp.ByQuery), chromedp.Evaluate(`(()=>{const d=`+doc+`,a=d.createElement('a');a.href='/today/?seat=manager:2';a.target='_blank';d.body.append(a);a.click()})()`, nil),
		seeChat("From Ben"), shown("team/"), wait(`window.samePage===true&&document.querySelector('#today-chat-input').offsetWidth>0&&document.querySelector('#today-chat-input').value===''`),
		clickChat("Ben"), clickChat("Ada"), wait(`document.querySelector('#today-chat-input').value.endsWith('for Ada')`),
		// A seat nobody holds: the open chat and its words stay as they are.
		chromedp.Evaluate(`(()=>{const d=`+doc+`,a=d.createElement('a');a.href='/today/?seat=manager:9';d.body.append(a);a.click()})()`, nil),
		seeChat("Sprint 9 has no manager"), seeChat("From Ada"), wait(`document.querySelector('#today-chat-input').value.endsWith('for Ada')`))
	run("today", chromedp.Click(link("today/"), chromedp.ByQuery), wait(`!document.querySelector('#today-app-frame')&&document.querySelector('#today-feed-frame').offsetWidth>200&&document.querySelector('.tc-edge .tc-title').textContent==='Today'`))

	// In a low window the page around the app stays where it is, so the way back
	// to a closed chat stays in sight.
	run("low window", chromedp.EmulateViewport(1440, 560), chromedp.Navigate(base+"/today/"), seeChat("From Ada"),
		chromedp.Click("#today-chat-hide", chromedp.ByQuery), chromedp.Click(link("sprint/"), chromedp.ByQuery), shown("sprint/"),
		wait(`document.querySelector('#today-app-frame').contentDocument.readyState==='complete'`), chromedp.Sleep(300*time.Millisecond))
	var low string
	run("way back", chromedp.Evaluate(`(b=>window.scrollY+' '+b.title+' '+(b.offsetWidth>0&&b.getBoundingClientRect().top>=0))(document.querySelector('#chat-btn'))`, &low))
	if low != "0 Show chat true" {
		t.Errorf("Sprint opened with the chat closed: scroll, button, in sight = %q", low)
	}
	run("chat comes back", chromedp.Click("#chat-btn", chromedp.ByQuery), seeChat("From Ada"))

	// A narrow screen does the same, one above the other, and shows what was opened.
	run("narrow", chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/today/"), seeChat("From Ada"), chromedp.Evaluate(`window.samePage=document.querySelector('#today-chat-input').value='half a thought'`, nil),
		chromedp.Click(link("team/"), chromedp.ByQuery), shown("team/"), wait(`document.querySelector('#today-chat-input').value===window.samePage`), wait(`(t=>t>=0&&t<innerHeight/2)(document.querySelector('.tc-edge').getBoundingClientRect().top)`))
	assertNoJSErrors(t, "beside", errs())
}

// Every page that reports the view opens beside the chat, fits there and keeps no
// header of its own; a page that does not report it opens as a full page.
func TestTodayReportedPagesBesideChat(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	panels := []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}
	var beside []Panel
	for _, p := range stockPanels() {
		if slices.Contains(p.Views, atlas.WebViewBeside) {
			beside = append(beside, p)
			panels = append(panels, p)
		} else if p.Name == "files" {
			panels = append(panels, p)
		}
	}
	base, ctx, errs := domEnvWrapped(t, Options{Panels: panels}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				json.NewEncoder(w).Encode(map[string]any{"seats": []any{
					map[string]any{"id": "manager:1", "agent_key": "one", "name": "Ada", "live": true},
				}, "messages": []map[string]string{{"role": "agent", "agent_key": "one", "text": "From Ada"}}})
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
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(6*time.Second))
	}
	choose := func(name string) chromedp.Action {
		return chromedp.Evaluate(`document.querySelector('.page-links a[data-app="`+name+`"]').click()`, nil)
	}
	run("open", chromedp.EmulateViewport(1280, 900), chromedp.Navigate(base+"/today/"), seeChat("From Ada"), typeChat("half a thought"),
		chromedp.Evaluate(`window.samePage=true`, nil))
	if len(beside) < 5 {
		t.Fatalf("only %d pages report the view", len(beside))
	}
	for _, p := range beside {
		run(p.Name, choose(p.Name),
			wait(`(d=>d?.readyState==='complete'&&d.location.pathname==='`+p.Path+`'&&['#bar','#app-foot'].every(s=>getComputedStyle(d.querySelector(s)).display==='none'))(document.querySelector('#today-app-frame')?.contentDocument)`),
			wait(`window.samePage===true&&document.querySelector('#today-chat-input').value==='half a thought'`), chromedp.Sleep(400*time.Millisecond))
		if dir := os.Getenv("BASHY_TEST_SHOTS"); dir != "" {
			var buf []byte
			run("picture", chromedp.CaptureScreenshot(&buf))
			_ = os.WriteFile(filepath.Join(dir, "views-"+p.Name+".png"), buf, 0o644)
		}
		var over int
		run(p.Name+" width", chromedp.Evaluate(`(d=>d.scrollWidth-d.clientWidth)(document.querySelector('#today-app-frame').contentDocument.documentElement)`, &over))
		if over > 0 {
			t.Errorf("%s is %d px too wide beside the chat", p.Name, over)
		}
	}
	// Inbox and Messages keep their filter in the address, and it stays theirs.
	for _, path := range []string{"/inbox/", "/mb/"} {
		run("reload "+path, chromedp.Navigate(base+path+"?x=1"), chromedp.Sleep(500*time.Millisecond), chromedp.Reload(),
			wait(`location.pathname==='`+path+`'&&location.search==='?x=1'`))
	}
	run("back on today", chromedp.Navigate(base+"/today/"), seeChat("From Ada"))
	run("files is a full page", chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := chromedp.RunResponse(ctx, choose("files"))
		return err
	}), wait(`location.pathname.startsWith('/files/')`))
	assertNoJSErrors(t, "reported pages", errs())
}

// The feed is hostile by assumption. It may now load Sprint in its own frame,
// but as a stranger: no session, no way to call the console, the page around
// it unchanged.
func TestTodayFeedGainsNothingFromFrames(t *testing.T) {
	var mu sync.Mutex
	var asked, session []string
	feed := newFakeTodayFeed(t, `<p>Feed</p><script>
		fetch('/api/sprint').catch(()=>{});
		setTimeout(()=>{location.href='/sprint/?from=feed'}, 700);
	</script>`)
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Origin") == "null" || r.URL.Query().Get("from") == "feed" {
				mu.Lock()
				asked = append(asked, r.Method+" "+r.URL.Path)
				if c, err := r.Cookie("probe"); err == nil {
					session = append(session, r.URL.Path+" "+c.Value)
				}
				mu.Unlock()
			}
			next.ServeHTTP(w, r)
		})
	})
	u, _ := url.Parse(base)
	if err := chromedp.Run(ctx,
		network.SetCookie("probe", "person").WithDomain(u.Hostname()).WithPath("/").WithHTTPOnly(true).WithSameSite(network.CookieSameSiteLax),
		chromedp.Navigate(base+"/today/"), chromedp.Sleep(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify([location.pathname,!!document.querySelector('#today-chat-input'),(()=>{try{return !!document.querySelector('#today-feed-frame').contentDocument}catch{return false}})()])`, &state)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("feed's requests: %v", asked)
	if len(asked) == 0 {
		t.Fatal("the feed never tried, so this proves nothing")
	}
	if len(session) != 0 {
		t.Fatalf("the feed used the person's session: %v", session)
	}
	for _, a := range asked {
		if !strings.HasPrefix(a, "GET ") {
			t.Errorf("the feed could change something: %s", a)
		}
	}
	if state != `["/today/",true,false]` {
		t.Fatalf("the page around the feed changed: %s", state)
	}
}
