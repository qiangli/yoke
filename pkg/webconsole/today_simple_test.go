//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// The browser sees ordinary names, not the routing values checked at the server.
type chatAction struct {
	Seat, Text, ID, Name, Project, Task string
	Unattended                          bool
}
type firstVisit struct {
	sync.Mutex
	starts, posts []chatAction
	failed        bool
}

func visitChat(t *testing.T) (context.Context, *firstVisit) {
	f := &firstVisit{}
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/team" && !strings.HasPrefix(r.URL.Path, "/api/today/chat/") {
				next.ServeHTTP(w, r)
				return
			}
			f.Lock()
			defer f.Unlock()
			encode := func(v any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(v) }
			read := func() chatAction {
				var a chatAction
				if err := json.NewDecoder(r.Body).Decode(&a); err != nil {
					t.Error(err)
				}
				return a
			}
			switch r.URL.Path {
			case "/api/team":
				encode(map[string]any{"members": []any{map[string]string{"agent_key": "key-yara", "name": "yara", "nick": "Yara"}, map[string]string{"agent_key": "key-maya", "name": "maya", "nick": "Maya"}}})
			case "/api/today/chat/projects":
				encode([]any{map[string]string{"id": "alpha", "name": "Garden"}, map[string]string{"id": "beta", "name": "Orchard"}})
			case "/api/today/chat/session":
				a := read()
				f.starts = append(f.starts, a)
				if f.failed {
					w.WriteHeader(503)
					encode(map[string]string{"error": "No capacity."})
					return
				}
				encode(map[string]string{"seat": "member:yara"})
			case "/api/today/chat/messages":
				if r.Method == "POST" {
					f.posts = append(f.posts, read())
					encode(map[string]bool{"ok": true})
					return
				}
				seats := []map[string]string{{"id": "assistant", "name": "Silas"}, {"id": "manager:11", "agent_key": "key-maya", "name": "maya", "task": "Garden plan"}, {"id": "supervisor:12", "agent_key": "key-maya", "name": "maya", "task": "Seeds"}}
				if len(f.starts) > 0 && !f.failed {
					seats = append(seats, map[string]string{"id": "member:yara", "name": "yara"})
				}
				messages := []map[string]string{{"role": "assistant", "text": "Good morning"}, {"role": "agent", "seat": "supervisor:12", "text": "Seeds ready"}}
				for _, a := range f.posts {
					messages = append(messages, map[string]string{"role": "owner", "text": a.Text, "seat": a.Seat}, map[string]string{"role": "agent", "text": "Received " + a.Text, "seat": a.Seat})
				}
				encode(map[string]any{"can_start": true, "assistant_name": "Silas", "seats": seats, "messages": messages})
			default:
				http.NotFound(w, r)
			}
		})
	}
	base, ctx, _ := todayDOMEnv(t, "<p>Today</p>", wrap)
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/"), seeChat("Good morning")); err != nil {
		t.Fatal(err)
	}
	return ctx, f
}
func useChat(t *testing.T, ctx context.Context, steps ...chromedp.Action) {
	t.Helper()
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := chromedp.Run(c, steps...); err != nil {
		var text string
		chromedp.Run(ctx, chromedp.Text("body", &text, chromedp.ByQuery))
		t.Fatalf("%v: %.450s", err, text)
	}
}
func seeChat(text string) chromedp.Action {
	b, _ := json.Marshal(text)
	return chromedp.Poll("document.body.innerText.includes("+string(b)+")", nil, chromedp.WithPollingTimeout(5*time.Second))
}
func clickChat(label string) chromedp.Action {
	return chromedp.Click(`//button[not(ancestor::*[@hidden]) and contains(.,'`+label+`')]`, chromedp.BySearch)
}
func typeChat(text string) chromedp.Action {
	return chromedp.SendKeys("textarea", text, chromedp.ByQuery)
}
func TestTodayAskAssistant(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, typeChat("Hello"), chromedp.KeyEvent(kb.Enter, chromedp.KeyModifiers(input.ModifierShift)), typeChat("How are you?"), chromedp.KeyEvent(kb.Enter), seeChat("Received Hello"))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || f.posts[0].Text != "Hello\nHow are you?" || f.posts[0].Seat != "assistant" || f.posts[0].ID == "" {
		t.Fatal(f.posts)
	}
}
func TestTodayWriteManager(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, typeChat("Later"), clickChat("Silas"), seeChat("runs: Garden plan"),
		chromedp.Poll(`Array.from(document.querySelectorAll('button strong')).filter(e=>e.offsetWidth).map(e=>e.innerText).join(',')==='Silas,Silas,Maya,Yara'`, nil),
		clickChat("Garden plan"), seeChat("Seeds ready"), typeChat("Update?"), clickChat("Send"), seeChat("Received Update?"),
		clickChat("Maya"), clickChat("Silas"), chromedp.Poll(`document.querySelector('textarea').value==='Later'&&!document.body.innerText.includes('Seeds ready')&&!document.body.innerText.includes('Update?')`, nil))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || f.posts[0].Seat != "manager:11" {
		t.Fatal(f.posts)
	}
}
func TestTodayStartAgent(t *testing.T) {
	ctx, f := visitChat(t)
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("Start and send"),
		chromedp.WaitVisible("select[aria-label=Project]", chromedp.ByQuery),
		chromedp.Focus("select[aria-label=Project]", chromedp.ByQuery), chromedp.KeyEvent("O"), chromedp.KeyEvent(kb.Tab),
		typeChat("Check soil"), chromedp.KeyEvent(kb.Enter), seeChat("Received Check soil"))
	f.Lock()
	defer f.Unlock()
	if len(f.starts) != 1 || f.starts[0].Name != "yara" || f.starts[0].Unattended || f.starts[0].Project != "beta" || len(f.posts) != 1 || f.posts[0].Text != "Check soil" || f.posts[0].Seat != "member:yara" {
		t.Fatal(f.starts, f.posts)
	}
}

func TestTodayStartFailure(t *testing.T) {
	ctx, f := visitChat(t)
	f.Lock()
	f.failed = true
	f.Unlock()
	useChat(t, ctx, clickChat("Silas"), clickChat("Yara"), seeChat("May work without asking me first"), chromedp.Focus("select[aria-label=Project]", chromedp.ByQuery), chromedp.KeyEvent("G"), chromedp.KeyEvent(kb.Tab), typeChat("Keep this"), clickChat("Start and send"), seeChat("No capacity."),
		chromedp.Poll(`document.querySelector("textarea").value==="Keep this"&&Array.from(document.links).some(a=>a.offsetWidth&&a.innerText==='Team')`, nil))
	f.Lock()
	if len(f.posts) > 0 || len(f.starts) != 1 {
		t.Error(f.posts, f.starts)
	}
	f.failed = false
	f.Unlock()
	useChat(t, ctx, clickChat("Start and send"), seeChat("Received Keep this"))
	f.Lock()
	defer f.Unlock()
	if len(f.posts) != 1 || len(f.starts) != 2 {
		t.Error(f.posts, f.starts)
	}
}
