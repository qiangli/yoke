//go:build verifydom

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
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

// layoutStill waits until the element has kept its place for a moment. The page
// still moves just after a new window size, and a click then lands beside it.
func layoutStill(selector string) chromedp.Action {
	return chromedp.Poll(fmt.Sprintf(`(()=>{const b=document.querySelector(%q).getBoundingClientRect(),now=performance.now(),at=[b.x,b.y].join();if(window.stillAt!==at){window.stillAt=at;window.stillSince=now}return now-window.stillSince>300})()`, selector), nil, chromedp.WithPollingTimeout(5*time.Second))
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
	useChat(t, ctx, typeChat("unsent"), chromedp.Focus("[role=separator]", chromedp.ByQuery), chromedp.KeyEvent(kb.ArrowRight), chromedp.Focus("[aria-label='Close chat']", chromedp.ByQuery), chromedp.KeyEvent(kb.Enter), layoutWait(`!bar.offsetWidth&&!chat.offsetWidth&&page.offsetWidth>1000&&document.activeElement.title==='Show chat'`))
	answer.Store(true)
	useChat(t, ctx, layoutWait(`document.activeElement.hasAttribute('data-unread')`), chromedp.KeyEvent(kb.Enter), seeChat("Ready now"), layoutWait(`draft.value==='unsent'&&bar.getAttribute('aria-valuenow')==='59'&&document.activeElement.title==='Close chat'`),
		chromedp.Click("[aria-label='Close page']", chromedp.ByQuery), layoutWait(`!page.offsetWidth&&chat.offsetWidth>1000&&document.activeElement.innerText==='Show brief'`),
		chromedp.Reload(), seeChat("Show brief"), clickChat("Show brief"), layoutWait(`bar.getAttribute('aria-valuenow')==='59'`),
		chromedp.EmulateViewport(390, 800), layoutWait(`!bar.offsetWidth&&chat.offsetWidth&&page.offsetWidth`), layoutStill("[aria-label='Close chat']"), chromedp.Click("[aria-label='Close chat']", chromedp.ByQuery), layoutWait(`!chat.offsetWidth&&page.offsetWidth`), chromedp.Click("#chat-btn", chromedp.ByQuery), layoutWait(`chat.offsetWidth&&page.offsetWidth&&!bar.offsetWidth`))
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

	// The header stays in this tab. Today remembers the page beside the chat, so
	// each round starts without it.
	for i, want := range []string{"/today/", "/sprint/", "/team/"} {
		if want == "/today/" {
			continue // Already on Today. The navigation case checks its current link.
		}
		useChat(t, ctx, page.BringToFront(), chromedp.Evaluate("sessionStorage.clear()", nil), chromedp.Navigate(base+"/today/"), layoutWait("document.querySelector('iframe').style.height==='604px'"),
			chromedp.Click(fmt.Sprintf("#today-nav a:nth-of-type(%d)", i+1), chromedp.ByQuery), chromedp.WaitVisible("body", chromedp.ByQuery))
		select {
		case path := <-hits:
			if path != want {
				t.Fatalf("header got %s, want %s", path, want)
			}
		case <-time.After(4 * time.Second):
			t.Fatalf("header did not reach %s", want)
		}
	}
}

func testTodayNavigation(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Today</p>")
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", LaunchPath: "/shape/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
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
		// The tiles still move while the page fills in, and a click would miss.
		useChat(t, ctx, layoutStill(".tile[data-app=today]"), chromedp.Click(".tile[data-app=today]", chromedp.ByQuery), chromedp.WaitVisible("#today-page", chromedp.ByQuery))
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
			want := strings.Replace("Brief:/today/ Sprint:/sprint/ Team:/team/", "/"+name+"/", "/"+name+"/*", 1)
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
			return [window.feedStats?'duplicate in frame':'',!stats.querySelector('.pulse-tile')?'plain text':'',!box.width||!box.height?'hidden':'',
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
		useChat(t, ctx, clickStill("[aria-label='Close page']"), layoutWait("!page.offsetWidth&&chat.offsetWidth"))
		check(fmt.Sprint(width, " chat"))
		useChat(t, ctx, clickChat("Show brief"), clickStill("[aria-label='Close chat']"), layoutWait("page.offsetWidth&&!chat.offsetWidth"))
		check(fmt.Sprint(width, " page"))
		useChat(t, ctx, chromedp.Click("#chat-btn", chromedp.ByQuery))
	}
}

// The strip draws any entry of the status text: a count, a share, a
// percentage, or plain words. Text from another computer stays text.
func TestTodayDashboardStrip(t *testing.T) {
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", nil)
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	const line = "1 agent live · 5 sprints running · 12 todos open · 4 of 5 machines online · cpu 42% · mem 95% · 3 orders to ship · all quiet · <img src=x> 7%"
	var got string
	useChat(t, ctx, chromedp.EmulateViewport(1250, 840), chromedp.Navigate(base+"/today/"), seeChat("agent live"),
		chromedp.Evaluate("window.todayPages.then(()=>{const p=document.querySelector('#today-status');p.show("+strconv.Quote(line)+");window.stripReady=true});void 0", nil),
		chromedp.Poll("!!window.stripReady", nil),
		chromedp.Evaluate(`(()=>{
			const p=document.querySelector('#today-status'),t=[...p.children],text=n=>n.textContent.replace(/\s+/g,' ').trim();
			const bad=[];
			if(t.map(text).join(' · ')!=="1 agent live · 5 sprints running · 12 todos open · 4 of 5 machines online · cpu 42% · mem high 95% · disk – · quota left – · – decisions · 3 orders to ship · all quiet · <img src=x> 7%")bad.push('text '+t.map(text).join(' · '));
			if(p.querySelector('img'))bad.push('markup drawn');
			const links=t.map(n=>n.href?n.pathname+n.hash:'').join(' ');
			if(links!=='/sprint/ /sprint/ /sprint/     /sprint/#quota /sprint/#needs   ')bad.push('links '+links);
			if(t[4].querySelector('.pulse-meter i').style.width!=='42%'||t[4].dataset.level||t[5].dataset.level!=='high')bad.push('meters');
			if(p.closest('#today-layout'))bad.push('inside a pane');
			t[0].focus();p.show("cpu 42% · 2 agents live");
			const now=[...p.children].map(text);
			if(text(document.activeElement)!=='2 agents live'||now.length!==9||now.filter(s=>s.includes('–')).join()!=='– sprints running,– todos open,– machines online,mem –,disk –,quota left –,– decisions')bad.push('update '+now);
			p.show('');if(p.offsetHeight)bad.push('empty strip shown');
			return bad.join(', ')})()`, &got))
	if got != "" {
		t.Fatal(got)
	}
}

// The readings arrive after the page. The panes must not move under the
// pointer when they do.
func TestTodayStripHoldsItsPlace(t *testing.T) {
	ctx, _ := layoutVisit(t)
	for _, width := range []int64{1250, 640, 390} {
		var shift float64
		useChat(t, ctx, chromedp.EmulateViewport(width, 844), chromedp.Evaluate(`(()=>{
			const p=document.querySelector('#today-status'),top=()=>document.querySelector('#today-layout').getBoundingClientRect().top;
			p.show('1 agent live · 5 sprints running · 12 todos open · 4 of 5 machines online · cpu 42% · mem 21% · disk 21%');
			const full=top(),fresh=p.cloneNode(false);p.replaceWith(fresh);if(fresh.innerText.trim())return 999;
			return Math.abs(full-top())})()`, &shift))
		if shift > 2 {
			t.Errorf("at %d px the panes move by %.1f px when the readings arrive", width, shift)
		}
		// A computer that has not measured itself yet sends counts only.
		useChat(t, ctx, chromedp.Evaluate(`(()=>{
			const p=document.querySelector('#today-status'),top=()=>document.querySelector('#today-layout').getBoundingClientRect().top;
			const waiting=top();p.show('1 agent live · 1 sprint running');const few=top();
			p.show('1 agent live · 5 sprints running · 12 todos open · 4 of 5 machines online · cpu 42% · mem 21% · disk 21%');
			return Math.max(Math.abs(waiting-few),Math.abs(few-top()))})()`, &shift))
		if shift > 2 {
			t.Errorf("at %d px the panes move by %.1f px when some readings are missing", width, shift)
		}
	}
}

// Below the other pane, the chat must not move while a short feed loads.
func TestTodayStackHoldsItsPlace(t *testing.T) {
	ctx, _ := visitChat(t)
	var moved string
	useChat(t, ctx, chromedp.EmulateViewport(390, 844), layoutWait("!bar.offsetWidth"), chromedp.Evaluate(`(()=>{
		const f=document.querySelector('#today-feed-frame'),top=()=>document.querySelector('#today-chat-card').getBoundingClientRect().top+scrollY;
		return ['120px','150px','392px'].map(h=>{f.style.height=h;return Math.round(top())}).filter((y,i,a)=>y!==a[0]).join()})()`, &moved))
	if moved != "" {
		t.Fatalf("the chat moved to %s as the feed loaded", moved)
	}
}

// Both panes are one pair of cards: the same top, bar, bottom, font and title
// size, their controls in the bar and the agent choice below it.
func TestTodayPanesAligned(t *testing.T) {
	ctx, _ := layoutVisit(t)
	check := func(label string, wide bool) {
		t.Helper()
		var got string
		useChat(t, ctx, chromedp.Evaluate(fmt.Sprintf(`(()=>{
			const q=s=>document.querySelector(s),box=s=>q(s).getBoundingClientRect(),near=(a,b)=>Math.abs(a-b)<1,bad=[];
			const edge=box('.tc-edge'),page=box('#today-feed-pane'),card=box('#today-chat-card'),head=box('#today-chat-head');
			if(%v){
				if(!near(edge.top,card.top))bad.push('tops '+edge.top+' '+card.top);
				if(!near(page.bottom,card.bottom))bad.push('bottoms '+page.bottom+' '+card.bottom);
				if(!near(box('#today-status').left,page.left)||!near(box('#today-status').right,card.right))bad.push('strip width');
			}
			if(!near(edge.height,head.height+1)&&!near(edge.height,head.height+2)&&!near(edge.height,head.height))bad.push('bars '+edge.height+' '+head.height);
			const titles=[...document.querySelectorAll('.tc-title')],style=n=>{const s=getComputedStyle(n);return [s.fontFamily,s.fontSize,s.fontWeight].join()};
			if(titles.map(n=>n.textContent).join()!=='Brief,Chat'&&titles.map(n=>n.textContent).join()!=='Chat,Brief')bad.push('titles');
			if(style(titles[0])!==style(titles[1]))bad.push('title fonts');
			const body=n=>{const s=getComputedStyle(n);return s.fontFamily+s.fontSize};
			if(body(q('#today-feed-pane'))!==body(q('#today-chat-card')))bad.push('body fonts');
			if(!q('#today-chat-head [aria-label="Close chat"]')||!q('.tc-edge [aria-label="Close page"]'))bad.push('close buttons');
			if(q('#today-chat-head').contains(q('#today-chat-agent'))||box('#today-chat-agent').top<head.bottom-1)bad.push('agent choice in the bar');
			if(q('[aria-label=More]')||document.body.innerText.includes('•••'))bad.push('menu');
			if(document.documentElement.scrollWidth>innerWidth)bad.push('overflow');
			return bad.join(', ')})()`, wide), &got))
		if got != "" {
			t.Errorf("%s: %s", label, got)
		}
	}
	check("wide", true)
	useChat(t, ctx, chromedp.EmulateViewport(1920, 1200), layoutWait("page.offsetWidth>600"))
	check("large", true)
	useChat(t, ctx, chromedp.EmulateViewport(390, 844), layoutWait("!bar.offsetWidth"))
	check("phone", false)
}

// A feed with no font of its own gets the chat's; its own font still wins.
func TestTodayFeedFont(t *testing.T) {
	const report = `<script>addEventListener('load',()=>{const s=getComputedStyle(document.body);parent.postMessage({font:s.fontSize+' '+s.fontFamily},'*')})</script>`
	for name, tc := range map[string]struct{ feed, want string }{
		"plain": {"<p>Feed</p>" + report, "15px ui-sans-serif"},
		"own":   {"<style>html{font:19px serif}</style><p>Feed</p>" + report, "19px serif"},
	} {
		base, ctx, _ := todayDOMEnv(t, tc.feed, nil)
		var got string
		if err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument("addEventListener('message',e=>{if(e.data?.font)window.feedFont=e.data.font})").Do(ctx)
			return err
		}), chromedp.Navigate(base+"/today/"), chromedp.Poll("window.feedFont", &got)); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("%s feed font %q, want %q", name, got, tc.want)
		}
	}
}
