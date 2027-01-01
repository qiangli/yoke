// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
)

// A-16: A message with a script tag, an event attribute, an image address or a
// script link runs nothing and loads nothing; the person sees it as text.
func TestChatTextIsInert(t *testing.T) {
	var hits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer sink.Close()

	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" && r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"messages":[{"speaker":"Assistant","role":"assistant","text":"<script>window.__xss=1</script> <img src=` + sink.URL + `/i.png onerror=\"window.__xss=2\"> [click](javascript:window.__xss=3) [docs](https://example.org/docs)"}]}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	base, ctx, _ := todayDOMEnv(t, `<!doctype html><html><body><p>ok</p></body></html>`, wrap)
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/")); err != nil {
		t.Fatal(err)
	}
	var xss int
	var slotText string
	if err := chromedp.Run(ctx,
		chromedp.WaitVisible(`#today-chat-slot`, chromedp.ByQuery),
		chromedp.Sleep(400*time.Millisecond),
		chromedp.Evaluate(`window.__xss || 0`, &xss),
		chromedp.Text(`#today-chat-slot`, &slotText, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if xss != 0 {
		t.Fatalf("chat message executed script (window.__xss=%d)", xss)
	}
	if hits.Load() != 0 {
		t.Fatalf("chat message loaded %d remote resource(s)", hits.Load())
	}
	if !strings.Contains(slotText, "<script>") {
		t.Fatalf("expected inert script tag to be visible as text, got %q", slotText)
	}
	if !strings.Contains(slotText, "https://example.org/docs") {
		t.Fatalf("expected safe link to show its address, got %q", slotText)
	}
}

// Review-1 #7 & review-2 #6: unique #today-chat-state id, Try again button on
// failed load, failed send keeps the typed draft text, and clicking Try again
// after a failed send re-sends that kept text.
func TestChatUIStatesAndDraft(t *testing.T) {
	var postCount atomic.Int32
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				if r.Method == http.MethodPost {
					postCount.Add(1)
				}
				http.Error(w, "offline", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	base, ctx, _ := todayDOMEnv(t, `<!doctype html><html><body><p>ok</p></body></html>`, wrap)
	var stateCount int
	var retryVisible bool
	var draftAfterFail string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/today/"),
		chromedp.WaitVisible(`#today-chat-retry`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll('#today-chat-state').length`, &stateCount),
		chromedp.Evaluate(`!document.querySelector('#today-chat-retry').hidden`, &retryVisible),
		chromedp.SendKeys(`#today-chat-input`, "keep this draft", chromedp.ByQuery),
		clickStill(`#today-chat-send`),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Value(`#today-chat-input`, &draftAfterFail, chromedp.ByQuery),
		clickStill(`#today-chat-retry`),
		chromedp.Sleep(250*time.Millisecond),
	); err != nil {
		t.Fatal(err)
	}
	if stateCount != 1 {
		t.Fatalf("expected exactly 1 #today-chat-state element, got %d", stateCount)
	}
	if !retryVisible {
		t.Fatalf("expected Try again button visible on failed load")
	}
	if draftAfterFail != "keep this draft" {
		t.Fatalf("failed send must keep typed draft, got %q", draftAfterFail)
	}
	if got := postCount.Load(); got != 2 {
		t.Fatalf("expected Try again after failed send to re-send (2 POSTs), got %d", got)
	}
}

// Review-5 #6: Real end-to-end browser test with NO wrapped /api/today/chat
// route and NO replaced Go function. Uses a real console handler, real
// team store (two enabled members), real meet DM room, and a fixture session reading its
// steer queue and using the real reply command.
func TestTodayChatEndToEnd(t *testing.T) {
	tmp := t.TempDir()
	bashyHome := filepath.Join(tmp, ".bashy")
	binDir := filepath.Join(tmp, "bin")
	flagFile := filepath.Join(tmp, "fail-once")
	if err := os.MkdirAll(filepath.Join(bashyHome, "fleet", "pool"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", tmp)
	t.Setenv("BASHY_HOME", bashyHome)
	isolateAssistantMeter(t, bashyHome)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	t.Setenv("USER", currentOSUser())
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "yara-fake", Nick: "Yara", Tool: "claude", Model: "m1"},
		{Name: "silas-fake", Nick: "Silas", Tool: "claude", Model: "m2"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bashyHome, "fleet", "pool", "settings.json"),
		[]byte(`{"bindings":["yara-fake","silas-fake"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	feed := newFakeTodayFeed(t, `<!doctype html><html><head><title>Today</title></head><body><h2>Work</h2><p>All steady.</p></body></html>`)
	s, h, closer, err := newHandler(Options{
		Ctx:   context.Background(),
		Names: []string{"127.0.0.1"},
		Panels: []Panel{
			{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	s.initLoginSessions()
	srv := httptest.NewServer(h)
	reply := chromedp.ActionFunc(func(ctx context.Context) error {
		posts, _, _, err := bus.Unseen("chat-steer-fixture", 10)
		if err != nil || len(posts) != 1 || !posts[0].Steer {
			return fmt.Errorf("expected one queued message, got %d: %v", len(posts), err)
		}
		id, msgs, _, err := meet.AssistantChatMessages(currentOSUser())
		if err != nil || len(msgs) == 0 {
			return fmt.Errorf("no owner message: %v", err)
		}
		m := msgs[len(msgs)-1]
		if m.Today == nil || m.Today.AssistantWindow == "" || m.Status != "waiting" || !strings.Contains(posts[0].Body, "reply "+m.Today.ID+" ") {
			return fmt.Errorf("incorrect delivery to fixture")
		}
		if err := bus.MarkSeen("chat-steer-fixture", posts[0].Seq); err != nil {
			return err
		}
		if os.Remove(flagFile) == nil {
			return meet.AppendEvent(id, meet.Event{Kind: "agent-mail", Speaker: "silas-fake", TS: time.Now(), Today: m.Today, Text: "boom internal stderr detail", Status: "error"})
		}
		cmd := meet.NewMeetCmd()
		cmd.SetArgs([]string{"dm", "assistant", "reply", m.Today.ID, "--json", "--", "Hello from your assistant!"})
		return cmd.ExecuteContext(ctx)
	})
	t.Cleanup(srv.Close)

	alloc, acancel := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	t.Cleanup(acancel)
	ctx, cancel := chromedp.NewContext(alloc)
	t.Cleanup(cancel)
	ctx, tcancel := context.WithTimeout(ctx, 60*time.Second)
	t.Cleanup(tcancel)

	// 1. Not signed in: page shows a "Sign in" link pointing to login?next=%2Ftoday%2F.
	var signInHref string
	var signInOK bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(srv.URL+"/today/"),
		chromedp.WaitVisible(`#today-chat-signin`, chromedp.ByQuery),
		chromedp.Poll(`['agent','send','input'].every(id=>!document.getElementById('today-chat-'+id).offsetWidth)`, nil, chromedp.WithPollingTimeout(time.Second)),
		chromedp.AttributeValue(`#today-chat-signin`, `href`, &signInHref, &signInOK, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("step 1 (not signed in): %v", err)
	}
	if !strings.Contains(signInHref, "login?next=") {
		t.Fatalf("expected Sign in link returning to Today, got %q", signInHref)
	}

	// Mint owner session cookie just as today_chat_test.go does.
	tok, err := s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(srv.URL)
	if err := chromedp.Run(ctx,
		network.SetCookie(sessionCookie, tok).WithDomain(u.Hostname()).WithPath("/"),
		chromedp.Navigate(srv.URL+"/today/"),
		// 2. No assistant chosen: agent list shows both members with friendly labels.
		chromedp.WaitVisible(`#today-chat-people .tc-agent`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("step 2 (agent list): %v", err)
	}
	if dir := os.Getenv("TODAY_SCREENSHOT_DIR"); dir != "" {
		var buf []byte
		if err := chromedp.Run(ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Sleep(150*time.Millisecond),
			chromedp.FullScreenshot(&buf, 90),
		); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "chat-choose.png"), buf, 0o644)
		}
	}

	// The owner chooses Silas on the Team page and comes back.
	if _, err := meet.AssignTodayAssistant(currentOSUser(), "silas-fake"); err != nil {
		t.Fatal(err)
	}
	liveChatFixture(t, "silas-fake")
	var headerTitle string
	if err := chromedp.Run(ctx,
		chromedp.Reload(),
		chromedp.WaitVisible(`#today-chat-title`, chromedp.ByQuery),
		chromedp.Click(`#today-chat-agent`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#today-chat-people .tc-agent')?.textContent.includes('Personal assistant')`, nil, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Poll(`document.querySelector('#today-chat-title')?.textContent === 'Silas'`, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Text(`#today-chat-title`, &headerTitle, chromedp.ByQuery),
	); err != nil {
		var curTitle, curState, agentsHTML string
		_ = chromedp.Run(ctx,
			chromedp.Text(`#today-chat-title`, &curTitle, chromedp.ByQuery),
			chromedp.Text(`#today-chat-state`, &curState, chromedp.ByQuery),
			chromedp.InnerHTML(`#today-chat-people`, &agentsHTML, chromedp.ByQuery),
		)
		t.Fatalf("step 2b (choose Silas) title=%q state=%q agent list=%q: %v", curTitle, curState, agentsHTML, err)
	}
	if headerTitle != "Silas" {
		t.Fatalf("expected header title Silas, got %q", headerTitle)
	}

	// 3. Send a message; the live session answers; friendly name shown (not raw id).
	var listText string
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(`#today-chat-input`, "hello silas", chromedp.ByQuery),
		chromedp.Click(`#today-chat-send`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelectorAll('#today-chat-stop').length===1`, nil, chromedp.WithPollingTimeout(5*time.Second)), reply,
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Hello from your assistant!')`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text(`#today-chat-list`, &listText, chromedp.ByQuery),
	); err != nil {
		var curList, curState string
		_ = chromedp.Run(ctx,
			chromedp.Text(`#today-chat-list`, &curList, chromedp.ByQuery),
			chromedp.Text(`#today-chat-state`, &curState, chromedp.ByQuery),
		)
		_, rawMsgs, _, _ := meet.AssistantChatMessages(currentOSUser())
		t.Fatalf("step 3 (reply from fakechat) state=%q list=%q msgs=%+v: %v", curState, curList, rawMsgs, err)
	}
	if strings.Contains(listText, "silas-fake") {
		t.Fatalf("raw agent id leaked into chat list: %q", listText)
	}
	// The real record carries the time of both sides' messages.
	useChat(t, ctx, chromedp.Poll(`!!document.querySelector('.tc-msg.tc-owner time[datetime]') && !!document.querySelector('.tc-msg:not(.tc-owner) time[datetime]')`, nil))
	if dir := os.Getenv("TODAY_SCREENSHOT_DIR"); dir != "" {
		var buf []byte
		if err := chromedp.Run(ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Sleep(150*time.Millisecond),
			chromedp.FullScreenshot(&buf, 90),
		); err == nil {
			_ = os.WriteFile(filepath.Join(dir, "chat-answered.png"), buf, 0o644)
		}
	}

	// 4. Failing agent shows plain words ("Your assistant could not answer.") + Try again.
	if err := os.WriteFile(flagFile, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var errText string
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(`#today-chat-input`, "retry me", chromedp.ByQuery),
		chromedp.Click(`#today-chat-send`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelectorAll('#today-chat-stop').length===1`, nil, chromedp.WithPollingTimeout(5*time.Second)), reply,
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Your assistant could not answer.')`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Text(`#today-chat-list`, &errText, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("step 4 (failing agent): %v", err)
	}
	if strings.Contains(errText, "boom internal stderr detail") {
		t.Fatalf("raw error detail leaked onto page: %q", errText)
	}
	// Click Try again -> succeeds!
	if err := chromedp.Run(ctx,
		chromedp.Click(`.tc-msg-retry`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelectorAll('#today-chat-stop').length===1`, nil, chromedp.WithPollingTimeout(5*time.Second)), reply,
		chromedp.Poll(`(document.querySelector('#today-chat-list')?.innerText.match(/Hello from your assistant!/g) || []).length >= 2`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("step 4b (retry): %v", err)
	}

	// Switching contacts keeps this conversation separate.
	if err := chromedp.Run(ctx, chromedp.Click("#today-chat-agent", chromedp.ByQuery),
		chromedp.Click("#today-chat-people .tc-agent:nth-of-type(2)", chromedp.ByQuery),
		chromedp.Text("#today-chat-list", &listText, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listText, "hello silas") {
		t.Fatalf("assistant history appeared in another conversation: %s", listText)
	}
}

func TestTodayPhoneEnded(t *testing.T) {
	var ended atomic.Bool
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/today/chat/messages" {
				next.ServeHTTP(w, r)
				return
			}
			seats := []map[string]any{{"id": "manager:2", "name": "Robin", "live": true}}
			if !ended.Load() {
				seats = append([]map[string]any{{"id": "manager:1", "name": "River", "live": true}}, seats...)
			}
			writeJSON(w, 200, map[string]any{"phone": true, "working": true, "seats": seats, "messages": []map[string]string{{"role": "agent", "text": "Last answer", "seat": "manager:1"}}})
		})
	}
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", wrap)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/today/"), chromedp.Poll(`document.body.innerText.includes("Last answer")`, nil)); err != nil {
		t.Fatal(err)
	}
	ended.Store(true)
	if err := chromedp.Run(ctx, chromedp.Poll(`document.body.innerText.includes("River's session has ended.") && document.body.innerText.includes("Last answer") && !document.querySelector("#today-chat-form").offsetHeight`, nil), chromedp.Click("#today-chat-agent", chromedp.ByQuery), chromedp.Click(".tc-agent[data-agent=Robin]", chromedp.ByQuery), chromedp.Poll(`document.querySelector("#today-chat-form").offsetHeight>0 && !document.body.innerText.includes("Last answer")`, nil)); err != nil {
		t.Fatal(err)
	}
}
