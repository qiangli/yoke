//go:build verifydom

package webconsole

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

func TestTeamVisibleBrowser(t *testing.T) {
	const data = `{"chain":[
 {"role":"owner","kind":"owner","name":"You"},
 {"role":"conductor:27","kind":"manager","member":"moss","name":"Moss","sprint":27,"sprint_title":"Plan the garden","reports_to":"owner","running":true},
 {"role":"worker","kind":"worker","member":"lark","name":"Lark","reports_to":"conductor:27","sprint":27,"running":true,"task":"Choose a planting date"},
 {"role":"worker","kind":"worker","member":"reed","name":"Reed","reports_to":"conductor:27","sprint":27,"running":true,"task":"Check the seed order"}],
 "members":[
 {"name":"lark","nick":"Lark","agent_key":"lark","sessions":2,"working":true,"leased":true,"state":"waiting_owner","sprint":27,"task":"Choose a planting date","since":"2026-12-30T08:40:00-08:00","last_output":"2026-12-30T09:14:00-08:00","window":"11111111111111111111111111111111"},
 {"name":"reed","nick":"Reed","agent_key":"reed","working":true,"leased":false,"one_shot":true,"starter":"Someone else","reports_to":"conductor:27","state":"quiet","sprint":27,"task":"Check the seed order","since":"2026-12-30T08:44:00-08:00","last_output":"2026-12-30T09:01:00-08:00","window":"22222222222222222222222222222222"},
 {"name":"moss","nick":"Moss","agent_key":"moss","working":true,"leased":false,"state":"working","sprint":27,"task":"Plan the garden","since":"2026-12-30T08:30:00-08:00","last_output":"2026-12-30T09:19:00-08:00","window":"33333333333333333333333333333333"},
 {"name":"fern","nick":"Fern","agent_key":"44444444444444444444444444444444","state":"free"}]}`
	var visitor atomic.Bool
	starts := make(chan string, 4)
	sent := make(chan string, 4)
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				if r.URL.Query().Get("preview") != "" {
					io.WriteString(w, `{"lines":"Garden notes ready"}`)
					return
				}
				io.WriteString(w, data)
			case "/api/today/chat/projects":
				io.WriteString(w, "[]")
			case "/api/today/chat/session":
				b, _ := io.ReadAll(r.Body)
				starts <- string(b)
				io.WriteString(w, `{"seat":"member:fern"}`)
			case "/api/today/chat/messages":
				if visitor.Load() {
					io.WriteString(w, `{"can_start":false,"seats":[{"id":"session:lark","name":"Lark","live":true}],"messages":[]}`)
					return
				}
				if r.Method == "POST" {
					b, _ := io.ReadAll(r.Body)
					sent <- string(b)
					io.WriteString(w, `{"ok":true}`)
					return
				}
				io.WriteString(w, `{"can_start":true,"seats":[{"id":"session:old","name":"Lark","live":true,"agent_key":"old","session_key":"55555555555555555555555555555555"},{"id":"session:lark","name":"Lark","live":true,"agent_key":"lark","session_key":"11111111111111111111111111111111"},{"id":"manager:27","name":"Moss","live":true,"agent_key":"moss","session_key":"33333333333333333333333333333333"}],"messages":[]}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	for _, width := range []int64{1280, 390} {
		for _, view := range []struct{ id, name string }{{"chain", "Organization"}, {"work", "Assignments"}, {"members", "Members"}} {
			var buf []byte
			var order string
			var overflow bool
			if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, map[int64]int64{1280: 960, 390: 1520}[width]), chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="`+view.id+`"]`, chromedp.ByQuery),
				chromedp.Poll(fmt.Sprintf(`document.querySelector("#team-views [aria-pressed=true]").textContent === %q`, view.name), nil),
				chromedp.Evaluate(`Array.from(document.querySelectorAll('.tm-work[data-state]'),e=>e.dataset.state).join(',')`, &order),
				chromedp.Evaluate(`document.documentElement.scrollWidth>innerWidth`, &overflow),
				chromedp.FullScreenshot(&buf, 100)); err != nil {
				t.Fatal(err)
			}
			if overflow || order != "waiting_owner,quiet,working,free" {
				t.Fatalf("width %d, overflow %t, order %s", width, overflow, order)
			}
			if dir := os.Getenv("TEAM_SCREENSHOT_DIR"); dir != "" {
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("Team-%s-%d.png", strings.ToLower(view.name), width)), buf, 0644); err != nil {
					t.Fatal(err)
				}
			}
		}
		for _, name := range []string{"Reed", "Lark"} {
			if err := chromedp.Run(ctx, chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery), chromedp.Click(`#team-chain a[aria-label="Open chat with `+name+`"]`, chromedp.ByQuery),
				chromedp.WaitReady("#today-chat-card", chromedp.ByQuery), chromedp.Poll(`document.body.innerText.includes("Garden notes ready")`, nil, chromedp.WithPollingTimeout(6*time.Second))); err != nil {
				var body string
				chromedp.Run(ctx, chromedp.Text("body", &body, chromedp.ByQuery))
				t.Fatalf("%s %v %s %v", name, err, body, errs())
			}
			if name == "Reed" {
				if err := chromedp.Run(ctx, chromedp.Poll(`document.querySelector('#today-chat-form').hidden && document.body.innerText.includes("Contact Moss") && !!document.querySelector("#today-chat-starter")`, nil), chromedp.Navigate(base+"/team/")); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('#today-chat-agent').click()`, nil),
				chromedp.Poll(`!!document.querySelector('#today-chat-people [data-agent="old"]')?.offsetWidth && document.querySelector('#today-chat-people [data-agent="lark"]')?.getAttribute('aria-current')==='true'`, nil, chromedp.WithPollingTimeout(5*time.Second)),
				chromedp.Evaluate(`document.querySelector('#today-chat-agent').click()`, nil),
				chromedp.SendKeys("#today-chat-input", "Plant in April\r", chromedp.ByQuery)); err != nil {
				t.Fatal(err)
			}
			select {
			case body := <-sent:
				if !strings.Contains(body, `"seat":"session:lark"`) || !strings.Contains(body, "Plant in April") {
					t.Fatal(body)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("missing answer")
			}
		}
		openFern := func() {
			if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="work"]`, chromedp.ByQuery), chromedp.Click(`#team-work a[aria-label="Open chat with Fern"]`, chromedp.ByQuery), chromedp.WaitReady("#today-chat-card", chromedp.ByQuery)); err != nil {
				t.Fatal(err)
			}
		}
		openFern()
		if err := chromedp.Run(ctx, chromedp.Poll(`!!document.querySelector('#today-chat-start-session')?.offsetWidth`, nil, chromedp.WithPollingTimeout(4*time.Second))); err != nil {
			t.Fatal("start prompt", err)
		}
		if len(starts) != 0 {
			t.Fatal("started on open")
		}
		if err := chromedp.Run(ctx, chromedp.Click("#today-chat-start-session", chromedp.ByQuery), chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery), chromedp.Poll(`!document.querySelector('#today-chat-send').disabled`, nil), chromedp.SendKeys("#today-chat-input", "Water the garden\r", chromedp.ByQuery)); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-starts:
			if !strings.Contains(req, `"name":"fern"`) {
				t.Fatal(req)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("no start")
		}
		select {
		case req := <-sent:
			if !strings.Contains(req, `"seat":"member:fern"`) {
				t.Fatal(req)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("no message")
		}
		visitor.Store(true)
		openFern()
		if err := chromedp.Run(ctx, chromedp.Poll(`document.body.innerText.includes("Lark") && !document.querySelector("#today-chat-start-session")?.offsetWidth`, nil, chromedp.WithPollingTimeout(5*time.Second))); err != nil {
			t.Fatal("visitor", err)
		}
		visitor.Store(false)

	}
	assertNoJSErrors(t, "Team visible", errs())
}

func TestTeamVisibleDefaultView(t *testing.T) {
	var state atomic.Value
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" {
				fmt.Fprintf(w, `{"members":[{"name":"fern","state":"free"},{"name":"reed","state":%q}]}`, state.Load())
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	for _, tc := range []struct{ state, view string }{
		{"free", "Members"}, {"stopped", "Members"}, {"unknown", "Members"},
		{"working", "Assignments"}, {"waiting_owner", "Assignments"}, {"quiet", "Assignments"}, {"waiting_member", "Assignments"},
	} {
		state.Store(tc.state)
		var view string
		if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"),
			chromedp.Poll(`(() => {
				const row = document.querySelector('#team-work .tm-work[data-state]');
				const card = document.querySelector('#team-list .tm-card');
				if (!row || !card || !document.querySelector('#team-views [aria-pressed=true]')) return false;
				return row.offsetWidth ?
				([...document.querySelectorAll('.tm-work .tm-badge')].every(b =>
					b.scrollWidth <= b.clientWidth && b.lastChild.offsetHeight <= parseFloat(getComputedStyle(b).lineHeight) + 1
				) ? 'Assignments' : 'Assignments with overflowing or wrapped state') :
				card.offsetWidth ? 'Members' : 'neither';
			})()`, &view, chromedp.WithPollingTimeout(5*time.Second)),
		); err != nil {
			t.Fatal(err)
		}
		if view != tc.view {
			t.Errorf("%s opened %s, want %s", tc.state, view, tc.view)
		}
	}
	assertNoJSErrors(t, "Team default view", errs())
}
