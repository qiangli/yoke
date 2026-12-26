//go:build verifydom

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/qiangli/yoke/pkg/atlas"
)

func layoutVisit(t *testing.T) (context.Context, *atomic.Bool) {
	var answer atomic.Bool
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/today/chat/messages" {
				next.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if answer.Load() {
				w.Write([]byte(`{"assistant_name":"Ana","messages":[{"role":"assistant","text":"Ready now"}]}`))
			} else {
				w.Write([]byte(`{"assistant_name":"Ana","working":true,"messages":[]}`))
			}
		})
	})
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(1250, 840), chromedp.Navigate(base+"/today/"), seeChat("Ana is working"), chromedp.ActionFunc(waitTodayFrameReady)); err != nil {
		t.Fatal(err)
	}
	return ctx, &answer
}

func layoutWait(s string) chromedp.Action {
	return chromedp.Poll(`(()=>{const bar=document.querySelector('[role=separator]'),page=document.querySelector('#today-feed-pane'),chat=document.querySelector('#today-chat-slot'),draft=document.querySelector('textarea');return !!(`+s+`)})()`, nil, chromedp.WithPollingTimeout(5*time.Second))
}

func TestTodayDivider(t *testing.T) {
	ctx, _ := layoutVisit(t)
	var x, y float64
	useChat(t, ctx, chromedp.Focus("textarea", chromedp.ByQuery), typeChat("still here"), chromedp.Evaluate(`(()=>{window.frameBefore=document.querySelector('iframe');const r=document.querySelector('[role=separator]').getBoundingClientRect();return r.x+r.width/2})()`, &x), chromedp.Evaluate(`document.querySelector('[role=separator]').getBoundingClientRect().y+125`, &y))
	useChat(t, ctx, input.DispatchMouseEvent(input.MousePressed, x, y).WithButton(input.Left).WithButtons(1).WithClickCount(1),
		input.DispatchMouseEvent(input.MouseMoved, 80, y).WithButton(input.Left).WithButtons(1),
		chromedp.MouseEvent("mouseReleased", 80, y, chromedp.ButtonLeft, chromedp.ClickCount(1)))
	useChat(t, ctx, layoutWait(`page.offsetWidth>=320&&page.offsetWidth<350&&draft.value==='still here'&&draft===document.activeElement&&document.querySelector('iframe')===window.frameBefore`))
	useChat(t, ctx, chromedp.Focus("[role=separator]", chromedp.ByQuery), chromedp.KeyEvent(kb.End))
	useChat(t, ctx, layoutWait(`chat.offsetWidth>=320&&chat.offsetWidth<350`), chromedp.KeyEvent(kb.ArrowLeft))
	useChat(t, ctx, layoutWait(`chat.offsetWidth>=340`))
	useChat(t, ctx, chromedp.DoubleClick("[role=separator]", chromedp.ByQuery), layoutWait(`bar.getAttribute('aria-valuenow')==='57'`))
	useChat(t, ctx,
		input.DispatchTouchEvent(input.TouchStart, []*input.TouchPoint{{X: x, Y: y}}),
		input.DispatchTouchEvent(input.TouchMove, []*input.TouchPoint{{X: x - 90, Y: y}}),
		input.DispatchTouchEvent(input.TouchEnd, []*input.TouchPoint{}),
		layoutWait("Number(bar.getAttribute('aria-valuenow')) < 55 && draft.value === 'still here'"))
}

func TestTodayClosePanels(t *testing.T) {
	ctx, answer := layoutVisit(t)
	useChat(t, ctx, typeChat("unsent"), chromedp.Focus("[role=separator]", chromedp.ByQuery), chromedp.KeyEvent(kb.ArrowRight), chromedp.Focus("[aria-label='Close chat']", chromedp.ByQuery), chromedp.KeyEvent(kb.Enter), layoutWait(`!bar.offsetWidth&&!chat.offsetWidth&&page.offsetWidth>1000&&document.activeElement.innerText==='Show chat'`))
	answer.Store(true)
	useChat(t, ctx, layoutWait(`document.activeElement.hasAttribute('data-unread')`), chromedp.KeyEvent(kb.Enter), seeChat("Ready now"), layoutWait(`draft.value==='unsent'&&bar.getAttribute('aria-valuenow')==='59'&&document.activeElement.title==='Close chat'`),
		chromedp.Click("[aria-label='Close page']", chromedp.ByQuery), layoutWait(`!page.offsetWidth&&chat.offsetWidth>1000&&document.activeElement.innerText==='Show page'`),
		chromedp.Reload(), seeChat("Show page"), clickChat("Show page"), layoutWait(`bar.getAttribute('aria-valuenow')==='59'`),
		chromedp.EmulateViewport(390, 800), layoutWait(`!bar.offsetWidth&&chat.offsetWidth&&page.offsetWidth`), chromedp.Click("[aria-label='Close chat']", chromedp.ByQuery), layoutWait(`!chat.offsetWidth&&page.offsetWidth`), clickChat("Show chat"), layoutWait(`chat.offsetWidth&&page.offsetWidth&&!bar.offsetWidth`))
}

func TestTodayLocalLinks(t *testing.T) {
	t.Run("navigation", testTodayNavigation)
	// A sandboxed shaped page draws exactly the links it receives.
	feed := newFakeTodayFeed(t, `<style>body{margin:0}a{display:block;height:36px}</style><body><script>
 fetch('./data.json').then(r=>r.json()).then(doc=>{
 const urls=[...doc.sections[0].items.map(i=>i.link).filter(Boolean),...doc.links.map(l=>l.url)];
 for(const url of urls){const a=document.createElement('a');a.href=url;a.textContent=url;document.body.append(a)}
 window.parent.postMessage({bridge:'today',call:'size',height:600+urls.length},'*')
 });</script>`)
	feed.mu.Lock()
	feed.record = `{"sections":[{"id":"work","items":[{"title":"Rooms","link":"https://hub.invalid/view/meet"},{"title":"Links","link":"https://hub.invalid/view/sprint"},{"title":"Shaping","link":"https://hub.invalid/view/shape"},{"link":"https://hub.invalid/view/missing"}]}],"links":[{"label":"All apps","url":"https://hub.invalid/periscope/"}]}`
	feed.mu.Unlock()
	hits := make(chan string, 16)
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/today/chat/messages":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"assistant_name":"Ana","messages":[]}`))
			case "/api/apps":
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"apps":[{"name":"team","available":true,"status":"ready"},{"name":"meet","available":true,"status":"ready"},{"name":"sprint","available":true,"status":"ready"},{"name":"today","launch_path":"/shape/today/","available":true,"status":"ready"},{"name":"missing","available":true,"status":"stopped"}]}`))
			case "/team/", "/meet/", "/sprint/", "/shape/today/", "/":
				hits <- r.URL.Path
				w.Write([]byte("Local page"))
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/")); err != nil {
		t.Fatal(err)
	}
	var pos []float64
	useChat(t, ctx, layoutWait(`document.querySelector('iframe').style.height==='604px'`))
	for i, want := range []string{"/meet/", "/sprint/", "/shape/today/", "/"} {
		useChat(t, ctx, page.BringToFront(), chromedp.Poll("!document.hidden", nil),
			chromedp.Sleep(220*time.Millisecond),
			chromedp.Evaluate(`(()=>{const r=document.querySelector('iframe').getBoundingClientRect();return [r.left+30,r.top+18]})()`, &pos))
		useChat(t, ctx, chromedp.MouseClickXY(pos[0], pos[1]+36*float64(i)))
		select {
		case path := <-hits:
			if path != want {
				t.Fatalf("got %s want %s", path, want)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("did not reach %s at %v", want, pos)
		}
	}

	// The header and the chat menu navigate in the original tab.
	for _, section := range []struct {
		selector     string
		destinations []string
	}{
		{"#today-nav", []string{"/today/", "/sprint/", "/team/"}},
		{"#today-chat-menu", []string{"/sprint/", "/meet/", "/team/"}},
	} {
		for i, want := range section.destinations {
			useChat(t, ctx, page.BringToFront(), chromedp.Navigate(base+"/today/"), layoutWait("document.querySelector('iframe').style.height==='604px'"))
			if section.selector == "#today-chat-menu" {
				useChat(t, ctx, chromedp.Click("[aria-label=More]", chromedp.ByQuery))
			}
			if want == "/today/" {
				continue // Already on Today. The navigation case checks its current link.
			}
			useChat(t, ctx, chromedp.Click(fmt.Sprintf("%s a:nth-of-type(%d)", section.selector, i+1), chromedp.ByQuery), chromedp.WaitVisible("body", chromedp.ByQuery))
			select {
			case path := <-hits:
				if path != want {
					t.Fatalf("%s got %s, want %s", section.selector, path, want)
				}
			case <-time.After(4 * time.Second):
				t.Fatalf("%s did not reach %s", section.selector, want)
			}
		}
	}
}

func testTodayNavigation(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Today</p>")
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", LaunchPath: "/shape/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Mode: atlas.WebInProcess},
	}}, nil)
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	t.Run("launcher", func(t *testing.T) {
		var path string
		useChat(t, ctx, chromedp.Navigate(base+"/"), chromedp.WaitVisible(".tile[data-app=today]", chromedp.ByQuery), chromedp.Evaluate("document.querySelector('.tile[data-app=today]').pathname", &path))
		if path != "/today/" {
			t.Fatalf("Today tile opens %q", path)
		}
		useChat(t, ctx, chromedp.Click(".tile[data-app=today]", chromedp.ByQuery), chromedp.WaitVisible("#today-page", chromedp.ByQuery))
	})
	t.Run("alignment", func(t *testing.T) {
		var delta float64
		useChat(t, ctx, chromedp.Navigate(base+"/today/"), chromedp.WaitVisible("#today-phone svg", chromedp.ByQuery), chromedp.Evaluate(`(()=>{const mid=id=>{const r=document.querySelector(id+" svg").getBoundingClientRect();return r.top+r.height/2};return Math.abs(mid("#today-phone")-mid("#all-apps-btn"))})()`, &delta))
		if delta > 0.5 {
			t.Fatalf("phone and apps centers differ by %g px", delta)
		}
	})
	t.Run("pages", func(t *testing.T) {
		for _, name := range []string{"today", "sprint", "team"} {
			var links string
			useChat(t, ctx, chromedp.Navigate(base+"/"+name+"/"), chromedp.WaitReady("#bar", chromedp.ByQuery), chromedp.Evaluate(`Array.from(document.querySelectorAll('#bar nav a'),a=>a.textContent+":"+a.pathname+(a.getAttribute('aria-current')==='page'?'*':'')).join(' ')`, &links))
			want := strings.Replace("Today:/today/ Sprint:/sprint/ Team:/team/", "/"+name+"/", "/"+name+"/*", 1)
			if links != want {
				t.Errorf("%s links %q want %q", name, links, want)
			}
		}
	})
}

func TestTodayStatsPanel(t *testing.T) {
	base, ctx, _ := todayDOMEnv(t, `<script>
	fetch('./data.json').then(r=>r.json()).then(d=>parent.postMessage({probeStats:'stats' in d},'*'))
	</script>`, nil)
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, chromedp.EmulateViewport(1250, 840), chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(`addEventListener('message',e=>{if(typeof e.data?.probeStats==='boolean')window.feedStats=e.data.probeStats})`).Do(ctx)
		return err
	}), chromedp.Navigate(base+"/today/"), chromedp.Poll(`typeof window.feedStats==='boolean'&&document.querySelector('#today-status').textContent.includes('1 agent live')`, nil))
	check := func(label string) {
		t.Helper()
		var problem string
		useChat(t, ctx, chromedp.Evaluate(`(()=>{
			const stats=document.querySelector('#today-status'),box=stats.getBoundingClientRect();
			const layout=document.querySelector('#today-layout');
			return [window.feedStats?'duplicate in frame':'',!box.width||!box.height?'hidden':'',
			box.bottom>layout.getBoundingClientRect().top?'below panes':'',
			box.right>innerWidth+1||stats.scrollWidth>stats.clientWidth+1?'overflow':''].filter(Boolean).join(', ')
		})()`, &problem))
		if problem != "" {
			t.Errorf("%s: %s", label, problem)
		}
	}
	for _, width := range []int64{1250, 390} {
		useChat(t, ctx, chromedp.EmulateViewport(width, 844), layoutWait("chat.offsetWidth&&page.offsetWidth"))
		check(fmt.Sprint(width, " both"))
		useChat(t, ctx, chromedp.Click("[aria-label='Close page']", chromedp.ByQuery), layoutWait("!page.offsetWidth&&chat.offsetWidth"))
		check(fmt.Sprint(width, " chat"))
		useChat(t, ctx, clickChat("Show page"), chromedp.Click("[aria-label='Close chat']", chromedp.ByQuery), layoutWait("page.offsetWidth&&!chat.offsetWidth"))
		check(fmt.Sprint(width, " page"))
		useChat(t, ctx, clickChat("Show chat"))
	}
}
