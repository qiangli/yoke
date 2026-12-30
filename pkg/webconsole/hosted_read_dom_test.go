//go:build verifydom

package webconsole

import (
	"bytes"
	"context"
	"fmt"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"text/template"
	"time"
)

// Exercise the public client against a stand-in. The actual owner gate,
// transport budgets and vendored bytes are tested in the service.
func boardBrowser(t *testing.T, script string) {
	t.Helper()
	asset := func(name string) string {
		b, err := os.ReadFile("artifact/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var frame bytes.Buffer
	tmpl := template.Must(template.New("part").Parse(asset("today_board_frame.html")))
	probe := `addEventListener('message',()=>{parent.postMessage({type:'probe',text:document.body.innerText,buttons:document.querySelectorAll('button').length},'*')});`
	if err := tmpl.Execute(&frame, map[string]any{"Team": true, "Nonce": "fixture", "Scripts": []string{asset("team.js"), asset("today_board_frame.js"), probe}}); err != nil {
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
			fmt.Fprint(w, frame.String())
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
	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate(`(async()=>{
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
	boardBrowser(t, `if(!Array.from(links,l=>l.textContent).join('|').startsWith('Sprint|Team|Rooms · copy 2 min ago'))throw Error('menu');openTeam();await loaded()`)
}
