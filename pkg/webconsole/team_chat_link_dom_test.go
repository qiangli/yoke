//go:build verifydom

package webconsole

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// The chat link of a member opens the session that takes messages: from every
// tab of the Team page, for two members with alike names, for a steward with a
// window of its own, and by the member link a phone gets. Background work has
// neither messages nor a terminal; the chat says so and names who started it.
func TestTeamChatLinkOpensTheMember(t *testing.T) {
	const main, reed, turn = "11111111111111111111111111111111", "22222222222222222222222222222222", "33333333333333333333333333333333"
	const mossKey, reedKey = "44444444444444444444444444444444", "55555555555555555555555555555555"
	var phone atomic.Bool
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
					io.WriteString(w, `{"lines":""}`)
					return
				}
				if phone.Load() { // a phone learns no window; Reed is known by the turn at work only
					io.WriteString(w, `{"members":[{"name":"reed","nick":"Reed","agent_key":"`+reedKey+`","working":true,"state":"working"}]}`)
					return
				}
				io.WriteString(w, `{"chain":[{"role":"owner","kind":"owner","name":"You"},
 {"role":"assistant","kind":"assistant","member":"moss","name":"Moss","reports_to":"owner","running":true},
 {"role":"conductor:27","kind":"manager","member":"fern","name":"Fern","sprint":27,"reports_to":"owner","running":true},
 {"role":"steward","kind":"steward","member":"reed","name":"Reed","reports_to":"assistant","running":true}],
 "members":[
 {"name":"moss","nick":"Moss","agent_key":"`+mossKey+`","sessions":2,"working":true,"state":"working","window":"`+main+`"},
 {"name":"fern","nick":"Fern","agent_key":"66666666666666666666666666666666","state":"idle","window":"77777777777777777777777777777777"},
 {"name":"reeda","nick":"Reeda","agent_key":"reeda","working":true,"one_shot":true,"starter":"Moss","reports_to":"steward","state":"working","window":"`+turn+`"},
 {"name":"reed","nick":"Reed","agent_key":"`+reedKey+`","working":true,"state":"working","window":"`+reed+`"}]}`)
			case "/api/today/chat/messages":
				if r.Method == "POST" {
					body, _ := io.ReadAll(r.Body)
					sent <- string(body)
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, `{"ok":true}`)
					return
				}
				if phone.Load() {
					io.WriteString(w, `{"phone":true,"can_start":true,"messages":[],"seats":[
 {"id":"session:reed","name":"reed","nick":"Reed","live":true,"agent_key":"`+reed+`","session_key":"`+reed+`","member_key":"`+reedKey+`"}]}`)
					return
				}
				io.WriteString(w, `{"can_start":true,"can_terminal":true,"assistant_name":"Moss","messages":[],"seats":[
 {"id":"assistant","name":"Moss","live":true,"agent_key":"`+mossKey+`"},
 {"id":"session:fern","name":"fern","nick":"Fern","live":true,"agent_key":"77777777777777777777777777777777","session_key":"77777777777777777777777777777777","member_key":"66666666666666666666666666666666"},
 {"id":"member:moss","name":"moss","nick":"Moss","live":true,"agent_key":"`+mossKey+`","session_key":"`+main+`"},
 {"id":"session:reed","name":"reed","nick":"Reed","live":true,"agent_key":"`+reed+`","session_key":"`+reed+`","member_key":"`+reedKey+`"}]}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	// Another chat was open before; a link must not leave it there.
	open := func(from, name string, start ...chromedp.Action) {
		t.Helper()
		var head string
		err := chromedp.Run(ctx, append(start, chromedp.WaitReady("#today-chat-card", chromedp.ByQuery),
			chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent === '`+name+`' && !document.querySelector('#today-chat-form').hidden && !!document.querySelector('#today-chat-input').offsetWidth`, nil, chromedp.WithPollingTimeout(5*time.Second)))...)
		if err != nil {
			chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText || document.body.innerText`, &head))
			t.Errorf("%s, chat with %s: %v\n%s", from, name, err, head)
		}
	}
	for _, width := range []int64{1280, 390} {
		for _, view := range []string{"chain", "work"} {
			for _, name := range []string{"Moss", "Reed"} {
				list := map[string]string{"chain": "#team-chain", "work": "#team-work"}[view]
				open(view, name, chromedp.EmulateViewport(width, 1000), chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="`+view+`"]`, chromedp.ByQuery),
					chromedp.Click(list+` a[aria-label="Open chat with `+name+`"]`, chromedp.ByQuery))
			}
		}
		open("manager", "Fern", chromedp.Navigate(base+"/team/"),
			chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery),
			chromedp.Click(`#team-chain a[aria-label="Open chat with Fern"]`, chromedp.ByQuery))
		if err := chromedp.Run(ctx, chromedp.SendKeys("#today-chat-input", "Manager check", chromedp.ByQuery),
			chromedp.Click("#today-chat-send", chromedp.ByQuery)); err != nil {
			t.Fatal(err)
		}
		select {
		case body := <-sent:
			if !strings.Contains(body, `"seat":"session:fern"`) || !strings.Contains(body, "Manager check") {
				t.Fatalf("width %d, wrong manager message %s", width, body)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("width %d, manager chat did not send", width)
		}
		open("a phone's link", "Reed", chromedp.Navigate(base+"/today/?seat=member:"+reedKey))
		open("a phone's link", "Moss", chromedp.Navigate(base+"/today/?seat=member:"+mossKey))
	}
	says := func(what, text string, start ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, append(start, chromedp.Poll(`document.querySelector('#today-chat-card')?.innerText.includes("`+text+`") && !document.querySelector('#today-chat-form').offsetHeight`, nil, chromedp.WithPollingTimeout(5*time.Second)))...); err != nil {
			var body string
			chromedp.Run(ctx, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText || document.body.innerText`, &body))
			t.Errorf("%s: %v\n%s", what, err, body)
		}
	}
	says("background work", "Reeda is working in the background and takes no messages until this work ends. Contact Reed instead.", chromedp.Navigate(base+"/today/?seat=window:"+turn))
	says("its terminal", "Reeda is working in the background. That work has no terminal to show.", chromedp.Click("#today-chat-terminal", chromedp.ByQuery))
	// On a phone the message really goes to the window, not to the busy entry.
	phone.Store(true)
	open("a phone", "Reed", chromedp.Navigate(base+"/today/?seat=member:"+reedKey), chromedp.WaitVisible("#today-chat-input", chromedp.ByQuery),
		chromedp.SendKeys("#today-chat-input", "Water the seeds", chromedp.ByQuery), chromedp.Click("#today-chat-send", chromedp.ByQuery))
	select {
	case got := <-sent:
		if !strings.Contains(got, `"seat":"session:reed"`) {
			t.Errorf("the message went to %s", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("the message was not sent")
	}
	assertNoJSErrors(t, "team chat link", errs())
}

func TestLiveAssistantStop(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Brief</p>")
	var stopped atomic.Bool
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				io.WriteString(w, `{"members":[]}`)
			case "/api/today/chat/messages":
				io.WriteString(w, `{"assistant_name":"Fern","messages":[],"seats":[{"id":"assistant","name":"Fern","live":true,"session_key":"window"}]`)
				if !stopped.Load() {
					io.WriteString(w, `,"working":true,"assistant_turn":"first"`)
				}
				io.WriteString(w, "}")
			case "/api/today/chat/stop":
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || string(b) != `{"id":"first","window":"window"}` || stopped.Swap(true) {
					t.Error(string(b))
				}
				io.WriteString(w, `{"ok":true}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/"), chromedp.WaitVisible("#today-chat-stop", chromedp.ByQuery), chromedp.Click("#today-chat-stop", chromedp.ByQuery), chromedp.WaitNotPresent("#today-chat-stop", chromedp.ByQuery)); err != nil || !stopped.Load() {
		t.Fatal(err, errs())
	}
}
