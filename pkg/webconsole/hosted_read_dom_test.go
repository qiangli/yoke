//go:build verifydom

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// Exercise the public client against a stand-in. The actual owner gate,
// transport budgets and vendored bytes are tested in the service.
func boardBrowser(t *testing.T, script string) {
	t.Helper()
	boardWidth(t, 1280, script)
}
func boardWidth(t *testing.T, width int64, script string) {
	t.Helper()
	asset := func(name string) string {
		b, err := os.ReadFile("artifact/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var frame, sprint bytes.Buffer
	tmpl := template.Must(template.New("part").Parse(asset("today_board_frame.html")))
	probe := `addEventListener('message',()=>{parent.postMessage({type:'probe',text:document.body.innerText,overflow:document.documentElement.scrollWidth>innerWidth,buttons:document.querySelectorAll('button').length},'*')});`
	if err := tmpl.Execute(&frame, map[string]any{"Team": true, "Nonce": "fixture", "Scripts": []string{asset("team.js"), asset("today_board_frame.js"), probe}}); err != nil {
		t.Fatal(err)
	}
	if err := tmpl.Execute(&sprint, map[string]any{"Team": false, "Nonce": "fixture", "CSS": asset("app.css"), "Scripts": []string{asset("dashboard.js"), asset("board.js"), asset("today_board_frame.js"), probe}}); err != nil {
		t.Fatal(err)
	}
	html := `<!doctype html><meta charset="utf-8"><nav></nav><script>` + asset("today_boards.js") + `
 let hits=[],hidden=false,problem='',draft='',probe=null;
 const clock=Date.now;let offset=0;Date.now=()=>clock()+offset;
 Object.defineProperty(document,'hidden',{get:()=>hidden});
 const visible=()=>document.dispatchEvent(new Event('visibilitychange'));
 addEventListener('message',e=>{if(e.data.type==='probe') probe=e.data});
 const panel=todayBoards({menu:document.querySelector('nav'),machine:()=>'pin',account:'owner',rooms:new Date(clock()-120000).toISOString(),draft:s=>draft=s,closeMenu:()=>{}});
 const links=document.querySelectorAll('a'),frame=document.querySelector('iframe');
 const real=window.fetch;
 window.fetch=(url,opts)=>{
 hits.push(url);
 if(problem) return Promise.resolve(new Response(JSON.stringify({error:problem}),{status:403}));
 return real(url,opts);
 };
 function message(m){dispatchEvent(new MessageEvent('message',{origin:'null',source:frame.contentWindow,data:m}))}
 const ask={type:'ask-in-chat',member:'Mira',sprint:7};
 const openTeam=()=>links[1].click();
 </script>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, html)
		case "/api/today/frame":
			var q struct{ Op string }
			if json.NewDecoder(r.Body).Decode(&q) != nil {
				http.Error(w, "bad request", 400)
				return
			}
			if q.Op == "sprint" {
				fmt.Fprint(w, sprint.String())
			} else {
				fmt.Fprint(w, frame.String())
			}
		case "/api/today/sprint":
			fmt.Fprint(w, `{"op":"sprint","read_only":true,"sprints":[{"id":7,"column":"doing","title":"Field guide","stories":[]}]}`)
		case "/api/today/team":
			fmt.Fprint(w, `{"op":"team","read_only":true,"members":[{"name":"Mira","nick":"Mira"}],"sprint_ids":[7]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	defer stop()
	ctx, cancel := chromedp.NewContext(alloc)
	defer cancel()
	ctx, done := context.WithTimeout(ctx, 15*time.Second)
	defer done()
	var got string
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(srv.URL), chromedp.Evaluate(`(async()=>{
 const wait=async fn=>{for(let i=0;i<100;i++){if(fn())return;await new Promise(r=>setTimeout(r,20))}throw Error('timeout '+fn+' '+document.body.innerText)};
 const loaded=()=>wait(()=>probe?.text.includes('Mira'));
 `+script+`;return 'pass'})()`, &got, chromedp.EvalAsValue, awaitBoard)); err != nil || !strings.Contains(got, "pass") {
		t.Fatal(got, err)
	}
}
func awaitBoard(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }

func TestHostedReadFrameIsolation(t *testing.T) {
	boardBrowser(t, `openTeam();await loaded();
 if(frame.sandbox.value!=='allow-scripts'||frame.contentDocument||!frame.srcdoc.includes("connect-src 'none'"))throw Error('isolation');
 postMessage(ask,'*');message({...ask,member:'Unknown'});message({...ask,sprint:99});message({...ask,text:'send'});
 if(draft)throw Error('invalid draft')`)
}
func TestHostedReadSharedParts(t *testing.T) {
	boardBrowser(t, `openTeam();await loaded();if(probe.buttons!==0)throw Error('actions')`)
}
func TestHostedReadVisibilityAndBudget(t *testing.T) {
	boardBrowser(t, `hidden=true;openTeam();if(hits.length)throw Error('hidden');hidden=false;visible();await loaded();visible();visible();if(hits.length!==2)throw Error('budget')`)
}
func TestHostedReadRefusals(t *testing.T) {
	boardBrowser(t, `problem='Sign in again as the owner.';openTeam();await wait(()=>document.body.innerText.includes(problem));if(!frame.hidden||hits.length!==1)throw Error('refusal')`)
}
func TestHostedReadOldParts(t *testing.T) {
	boardBrowser(t, `problem='Update the satellite.';openTeam();await wait(()=>document.body.innerText.includes(problem));if(!frame.hidden)throw Error('old')`)
}
func TestHostedReadAssignmentDraft(t *testing.T) {
	boardBrowser(t, `openTeam();await loaded();message(ask);if(draft!=='Please assign Mira to sprint #7.'||hits.length!==2)throw Error('draft');offset=16000;panel.sent();await wait(()=>hits.length===4)`)
}
func TestHostedReadMenuEndToEnd(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		boardWidth(t, width, `if(!Array.from(links,l=>l.textContent).join('|').startsWith('Sprint|Team|Rooms · copy 2 min ago'))throw Error('menu');
 links[0].click(); await wait(()=>probe?.text.includes('Field guide'));
 if(probe.buttons||probe.overflow)throw Error('sprint controls or overflow');
 document.querySelector('dialog').close();openTeam();await loaded();
 if(probe.buttons||probe.overflow)throw Error('team controls or overflow')`)
	}
}
