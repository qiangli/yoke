//go:build verifydom

package webconsole

import (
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
	"github.com/qiangli/yoke/pkg/bus"
)

func TestMBChatLinkOpensTheSender(t *testing.T) {
	const main, reed, turn = "11111111111111111111111111111111", "22222222222222222222222222222222", "33333333333333333333333333333333"
	const mossKey, fernKey, xssKey = "44444444444444444444444444444444", "66666666666666666666666666666666", "88888888888888888888888888888888"
	const xssNick = `<img src=x onerror="window.mbXss=1">`

	boardInTemp(t,
		bus.Post{From: "moss", To: "all", Topic: "mb", Body: "Interactive session check"},
		bus.Post{From: "fern", To: "moss", Topic: "mb", Body: "Idle bench member post"},
		bus.Post{From: "reeda", To: "moss", Topic: "mb", Body: "One-shot background work"},
		bus.Post{From: "liqiang", To: "moss", Topic: "mb", Body: "Human owner post"},
		bus.Post{From: "steward", To: "all", Topic: "mb", Body: "Role sender post"},
		bus.Post{From: "all", To: "moss", Topic: "mb", Body: "Broadcast sender"},
		bus.Post{From: "ghost", To: "moss", Topic: "mb", Body: "Ended agent mentioning moss and fern in body"},
		bus.Post{From: "xss", To: "all", Topic: "mb", Body: "Name escaping check"},
	)

	var teamForbidden atomic.Bool
	sent := make(chan string, 4)
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "mb", Label: "Messages", Path: "/mb/", Available: true},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				if teamForbidden.Load() {
					http.Error(w, "Team request refused", http.StatusForbidden)
					return
				}
				if r.URL.Query().Get("preview") != "" {
					io.WriteString(w, `{"lines":""}`)
					return
				}
				io.WriteString(w, `{"members":[
 {"name":"moss","nick":"Moss","agent_key":"`+mossKey+`","working":true,"one_shot":true,"state":"working","window":"`+turn+`"},
 {"name":"moss","nick":"Moss","agent_key":"`+mossKey+`","working":true,"state":"working","window":"`+main+`"},
 {"name":"fern","nick":"Fern","agent_key":"`+fernKey+`","state":"free"},
 {"name":"reeda","nick":"Reeda","agent_key":"reeda","working":true,"one_shot":true,"starter":"Moss","state":"working","window":"`+turn+`"},
 {"name":"xss","nick":`+"\""+strings.ReplaceAll(xssNick, `"`, `\"`)+"\""+`,"agent_key":"`+xssKey+`","state":"idle"},
 {"name":"nolink","nick":"NoLink","state":"free"}]}`)
			case "/api/today/chat/messages":
				if r.Method == "POST" {
					body, _ := io.ReadAll(r.Body)
					sent <- string(body)
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, `{"ok":true}`)
					return
				}
				io.WriteString(w, `{"can_start":true,"can_terminal":true,"assistant_name":"Reed","messages":[],"seats":[
 {"id":"assistant","name":"Reed","live":true,"agent_key":"`+reed+`"},
 {"id":"session:moss","name":"moss","nick":"Moss","live":true,"agent_key":"`+mossKey+`","session_key":"`+main+`"},
 {"id":"session:fern","name":"fern","nick":"Fern","agent_key":"`+fernKey+`","member_key":"`+fernKey+`"}]}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})

	// Seed a read cursor so we can verify /mb/ never advances it.
	var whoText string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/mb/"),
		chromedp.WaitReady(".mb-post", chromedp.ByQuery),
		chromedp.Evaluate(`document.getElementById('mb-who').textContent`, &whoText),
	); err != nil {
		t.Fatal(err)
	}
	reader := strings.TrimPrefix(whoText, "signing as ")
	if reader == "" {
		t.Fatalf("unexpected #mb-who text %q", whoText)
	}
	if err := bus.MarkSeen(reader, 2); err != nil {
		t.Fatal(err)
	}
	beforeSeen := bus.SeenSeq(reader)

	for _, vp := range []struct {
		name string
		w, h int64
	}{{"desktop", 1280, 900}, {"phone", 390, 844}} {
		var labels []string
		var overflow bool
		var radius, xssCheck string
		var shot []byte
		if err := chromedp.Run(ctx,
			chromedp.EmulateViewport(vp.w, vp.h),
			chromedp.Navigate(base+"/mb/"),
			chromedp.WaitReady(".mb-post", chromedp.ByQuery),
			chromedp.Poll(`!!document.querySelector('.mb-post .tm-chat')`, nil, chromedp.WithPollingTimeout(3*time.Second)),
			chromedp.Evaluate(`[...document.querySelectorAll('.mb-post')].map(c => c.querySelector('.from').textContent + ':' + (c.querySelector('.tm-chat')?.getAttribute('aria-label') || 'none'))`, &labels),
			chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &overflow),
			chromedp.Evaluate(`getComputedStyle(document.querySelector('.mb-post .tm-chat')).borderRadius`, &radius),
			chromedp.Evaluate(`String(!!window.mbXss) + ':' + document.querySelectorAll('.mb-post .tm-chat img').length`, &xssCheck),
			chromedp.FullScreenshot(&shot, 100),
		); err != nil {
			t.Fatalf("%s: %v", vp.name, err)
		}
		if overflow {
			t.Errorf("%s (%dx%d): horizontal overflow", vp.name, vp.w, vp.h)
		}
		if radius != "50%" {
			t.Errorf("%s: .tm-chat borderRadius = %q, want 50%%", vp.name, radius)
		}
		if xssCheck != "false:0" {
			t.Errorf("%s: xssCheck = %q, want false:0", vp.name, xssCheck)
		}
		gotMap := strings.Join(labels, "|")
		for _, want := range []string{
			"moss:Open chat with Moss",
			"fern:Open chat with Fern",
			"reeda:Open chat with Reeda",
			"xss:Open chat with " + xssNick,
			"liqiang:none",
			"steward:none",
			"all:none",
			"ghost:none",
		} {
			if !strings.Contains(gotMap, want) {
				t.Errorf("%s: labels %q missing %q", vp.name, gotMap, want)
			}
		}
		if dir := os.Getenv("MB_SHOT_DIR"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "mb-"+vp.name+".png"), shot, 0o644); err != nil {
				t.Fatal(err)
			}
		}

		// Newest/interactive session rule: moss link points to window:main, not turn;
		// idle fern points to member:fernKey; one-shot reeda points to window:turn.
		var mossHref, fernHref, reedaHref string
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`document.querySelector('a.tm-chat[aria-label="Open chat with Moss"]').href`, &mossHref),
			chromedp.Evaluate(`document.querySelector('a.tm-chat[aria-label="Open chat with Fern"]').href`, &fernHref),
			chromedp.Evaluate(`document.querySelector('a.tm-chat[aria-label="Open chat with Reeda"]').href`, &reedaHref),
		); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(mossHref, "seat=window%3A"+main) {
			t.Errorf("%s: moss href = %q, want interactive window %s", vp.name, mossHref, main)
		}
		if !strings.Contains(fernHref, "seat=member%3A"+fernKey) {
			t.Errorf("%s: fern href = %q, want member %s", vp.name, fernHref, fernKey)
		}
		if !strings.Contains(reedaHref, "seat=window%3A"+turn) {
			t.Errorf("%s: reeda href = %q, want one-shot window %s", vp.name, reedaHref, turn)
		}

		// Open by keyboard (focus + Enter) and send a message to verify it reaches Today chat.
		if err := chromedp.Run(ctx,
			chromedp.Focus(`a.tm-chat[aria-label="Open chat with Moss"]`, chromedp.ByQuery),
			chromedp.SendKeys(`a.tm-chat[aria-label="Open chat with Moss"]`, "\r", chromedp.ByQuery),
			chromedp.WaitReady("#today-chat-card", chromedp.ByQuery),
			chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent === 'Moss' && !document.querySelector('#today-chat-form').hidden && !!document.querySelector('#today-chat-input').offsetWidth`, nil, chromedp.WithPollingTimeout(5*time.Second)),
			chromedp.SendKeys("#today-chat-input", "From board "+vp.name, chromedp.ByQuery),
			chromedp.Click("#today-chat-send", chromedp.ByQuery),
		); err != nil {
			t.Fatalf("%s keyboard open chat: %v", vp.name, err)
		}
		select {
		case body := <-sent:
			if !strings.Contains(body, `"seat":"session:moss"`) || !strings.Contains(body, "From board "+vp.name) {
				t.Fatalf("%s wrong chat message %s", vp.name, body)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s chat did not send", vp.name)
		}
	}

	// Read cursor on /mb/ must never advance.
	if after := bus.SeenSeq(reader); after != beforeSeen {
		t.Errorf("read mark advanced %d -> %d", beforeSeen, after)
	}

	// When /api/team is refused (e.g., paired device without team right),
	// /mb/ still shows posts without chat icons and with no JS errors.
	teamForbidden.Store(true)
	var postsCount, iconCount int
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/mb/"),
		chromedp.WaitReady(".mb-post", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('.mb-post').length`, &postsCount),
		chromedp.Evaluate(`document.querySelectorAll('.mb-post .tm-chat').length`, &iconCount),
	); err != nil {
		t.Fatal(err)
	}
	if postsCount != 8 || iconCount != 0 {
		t.Errorf("without /api/team: posts=%d icons=%d, want 8 and 0", postsCount, iconCount)
	}

	assertNoJSErrors(t, "mb chat link", errs())
}
