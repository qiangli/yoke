// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

type stuckFixture struct {
	sprintActive atomic.Int32
	todayActive  atomic.Int32
	sprintOpened atomic.Int32
	todayOpened  atomic.Int32

	mu          sync.Mutex
	agentsCount int
	messages    []map[string]any
	seatLive    bool
	posts       []struct{ ID, Text string }
	hangGets    int
	hangPosts   int
	hangAll     bool
	getCalls    int
	postCalls   int
	abortedGets atomic.Int32
	// view adds fields to the chat read, e.g. the paired phone's view.
	view map[string]any
}

func (f *stuckFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sprint/stream":
			f.sprintActive.Add(1)
			f.sprintOpened.Add(1)
			defer f.sprintActive.Add(-1)
			board := boardMapThrough(next, r)
			f.mu.Lock()
			ac := f.agentsCount
			f.mu.Unlock()
			if ac > 0 {
				board["page_counts"] = map[string]any{
					"agents": ac, "sessions": ac, "doing": 1, "managers": 1,
				}
			}
			writeStreamSnapshot(w, board)
			<-r.Context().Done()
			return
		case "/today/stream":
			f.todayActive.Add(1)
			f.todayOpened.Add(1)
			defer f.todayActive.Add(-1)
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprintf(w, "data: {\"type\":\"status\",\"stats\":\"1 agent live\"}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		case "/api/today/chat/messages":
			if r.Method == http.MethodPost {
				var body struct {
					ID   string `json:"id"`
					Text string `json:"text"`
					Seat string `json:"seat"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				f.mu.Lock()
				f.postCalls++
				f.posts = append(f.posts, struct{ ID, Text string }{body.ID, body.Text})
				shouldHang := f.hangAll || f.hangPosts > 0
				if f.hangPosts > 0 {
					f.hangPosts--
				}
				f.mu.Unlock()
				if shouldHang {
					<-r.Context().Done()
					return
				}
				f.mu.Lock()
				// Idempotent store by ID, matching server behavior.
				dup := false
				for _, m := range f.messages {
					if m["id"] == body.ID && body.ID != "" {
						dup = true
						break
					}
				}
				if !dup {
					f.messages = append(f.messages,
						map[string]any{"id": body.ID, "role": "owner", "text": body.Text, "seat": "assistant", "status": "answered", "ts": time.Now().UTC().Format(time.RFC3339)},
						map[string]any{"role": "assistant", "text": "Answer: " + body.Text, "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)},
					)
				}
				f.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": body.ID, "status": "delivered"})
				return
			}
			f.mu.Lock()
			f.getCalls++
			shouldHang := f.hangAll || f.hangGets > 0
			if f.hangGets > 0 {
				f.hangGets--
			}
			f.mu.Unlock()
			if shouldHang {
				<-r.Context().Done()
				f.abortedGets.Add(1)
				return
			}
			f.mu.Lock()
			msgs := append([]map[string]any(nil), f.messages...)
			live := f.seatLive
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			read := map[string]any{
				"working":  false,
				"messages": msgs,
				"seats":    []any{map[string]any{"id": "assistant", "name": "Ada", "live": live}},
			}
			for k, v := range f.view {
				read[k] = v
			}
			_ = json.NewEncoder(w).Encode(read)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func startStuckEnv(t *testing.T, f *stuckFixture) (string, context.Context) {
	t.Helper()
	stubFilterBoard(t)
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	opts := Options{
		Panels: []Panel{
			{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
			{Name: "sprint", Label: "Sprint", Path: "/sprint/", Available: true, Views: []string{atlas.WebViewBeside}},
			{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}, Mode: atlas.WebInProcess},
		},
	}
	base, rootCtx, _ := domEnvWrapped(t, opts, f.wrap)
	if err := chromedp.Run(rootCtx, chromedp.Navigate("about:blank")); err != nil {
		t.Fatal(err)
	}
	return base, rootCtx
}

func waitZeroStreams(t *testing.T, f *stuckFixture, label string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if f.sprintActive.Load() == 0 && f.todayActive.Load() == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s: hidden tab still holds streams: sprint=%d today=%d", label, f.sprintActive.Load(), f.todayActive.Load())
}

// Story bcdd47b90ea8: eight tabs of Brief, Sprint and Team in one browser;
// hidden tabs hold no stream and chat still sends and shows the answer.
func TestDOMChatEightTabsDoNotStall(t *testing.T) {
	f := &stuckFixture{
		seatLive: true,
		messages: []map[string]any{
			{"role": "owner", "text": "Earlier note", "seat": "assistant", "status": "answered", "ts": time.Now().UTC().Format(time.RFC3339)},
			{"role": "assistant", "text": "Earlier reply", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)},
		},
	}
	base, rootCtx := startStuckEnv(t, f)

	paths := []string{
		"/today/", "/sprint/", "/team/", "/today/",
		"/sprint/", "/team/", "/sprint/", "/today/",
	}
	var tabs []context.Context
	for i, p := range paths {
		tab, cancel := chromedp.NewContext(rootCtx)
		t.Cleanup(cancel)
		tabs = append(tabs, tab)
		// Attach the target to tab before using a per-navigation timeout, so
		// cancelling navCtx does not tear down the tab's CDP session.
		if err := chromedp.Run(tab); err != nil {
			t.Fatalf("attach tab %d: %v", i+1, err)
		}
		navCtx, navCancel := context.WithTimeout(tab, 10*time.Second)
		err := chromedp.Run(navCtx, chromedp.Navigate(base+p), page.BringToFront())
		navCancel()
		if err != nil {
			t.Fatalf("tab %d (%s) failed to load: %v (active streams sprint=%d today=%d)",
				i+1, p, err, f.sprintActive.Load(), f.todayActive.Load())
		}
	}

	// Wait briefly for hidden tabs to drop their streams.
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if f.sprintActive.Load() <= 1 && f.todayActive.Load() <= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if s, td := f.sprintActive.Load(), f.todayActive.Load(); s > 1 || td > 1 {
		t.Fatalf("8 tabs hold too many streams: sprint=%d today=%d (want <=1 each)", s, td)
	}

	// Active 8th tab is Brief: chat shows existing answer, sends a new message,
	// and displays the new answer without staying at Sending.
	chatTab := tabs[len(tabs)-1]
	opCtx, opCancel := context.WithTimeout(chatTab, 15*time.Second)
	defer opCancel()
	if err := chromedp.Run(opCtx,
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Earlier reply')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
		typeChat("Hello across eight tabs"),
		clickStill(`#today-chat-send`),
		chromedp.Poll(`(()=>{const t=document.querySelector('#today-chat-list')?.innerText||'';return t.includes('Answer: Hello across eight tabs')&&!t.includes('Sending…')})()`, nil, chromedp.WithPollingTimeout(8*time.Second)),
	); err != nil {
		var txt string
		_ = chromedp.Run(chatTab, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText||''`, &txt))
		t.Fatalf("chat stalled with 8 tabs open: %v (streams sprint=%d today=%d posts=%d)\nCARD:\n%s",
			err, f.sprintActive.Load(), f.todayActive.Load(), len(f.posts), txt)
	}
}

// Story bcdd47b90ea8: a hidden tab holds no stream and takes a fresh state when
// shown; an existing answer appears within 10 seconds after the page is visible.
func TestDOMHiddenTabClosesStreamAndRefreshesOnReturn(t *testing.T) {
	f := &stuckFixture{
		agentsCount: 2,
		seatLive:    false, // idle direct chat would otherwise wait 15s between polls
		messages: []map[string]any{
			{"role": "owner", "text": "Question while away", "seat": "assistant", "status": "waiting", "delivery": "Waiting for the session's next turn", "ts": time.Now().UTC().Format(time.RFC3339)},
		},
	}
	base, rootCtx := startStuckEnv(t, f)

	// 1. Sprint tab: holds stream while visible, drops to 0 when hidden, refreshes on return.
	sprintTab, sprintCancel := chromedp.NewContext(rootCtx)
	defer sprintCancel()
	if err := chromedp.Run(sprintTab,
		chromedp.Navigate(base+"/sprint/"),
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#page-counts')?.textContent.includes('2 agents live')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
	); err != nil {
		t.Fatalf("sprint load: %v", err)
	}
	if err := chromedp.Run(rootCtx, page.BringToFront()); err != nil {
		t.Fatal(err)
	}
	waitZeroStreams(t, f, "Sprint")
	f.mu.Lock()
	f.agentsCount = 7
	f.mu.Unlock()
	if err := chromedp.Run(sprintTab,
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#page-counts')?.textContent.includes('7 agents live')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
	); err != nil {
		t.Fatalf("sprint did not refresh on return from hidden: %v", err)
	}
	sprintCancel()
	waitZeroStreams(t, f, "Sprint closed")

	// 2. Team tab: holds stream while visible, drops to 0 when hidden, refreshes on return.
	teamTab, teamCancel := chromedp.NewContext(rootCtx)
	defer teamCancel()
	if err := chromedp.Run(teamTab,
		chromedp.Navigate(base+"/team/"),
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#page-counts')?.textContent.includes('7 agents live')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
	); err != nil {
		t.Fatalf("team load: %v", err)
	}
	if err := chromedp.Run(rootCtx, page.BringToFront()); err != nil {
		t.Fatal(err)
	}
	waitZeroStreams(t, f, "Team")
	f.mu.Lock()
	f.agentsCount = 9
	f.mu.Unlock()
	if err := chromedp.Run(teamTab,
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#page-counts')?.textContent.includes('9 agents live')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
	); err != nil {
		t.Fatalf("team did not refresh on return from hidden: %v", err)
	}
	teamCancel()
	waitZeroStreams(t, f, "Team closed")

	// 3. Brief tab: holds both streams while visible, drops both to 0 when hidden,
	// and shows an answer saved while hidden well within 10s of becoming visible.
	briefTab, briefCancel := chromedp.NewContext(rootCtx)
	defer briefCancel()
	if err := chromedp.Run(briefTab,
		chromedp.Navigate(base+"/today/"),
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Question while away')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
	); err != nil {
		t.Fatalf("brief load: %v", err)
	}
	if err := chromedp.Run(rootCtx, page.BringToFront()); err != nil {
		t.Fatal(err)
	}
	waitZeroStreams(t, f, "Brief")

	// Answer arrives while Brief is hidden.
	f.mu.Lock()
	f.messages[0]["status"] = "answered"
	delete(f.messages[0], "delivery")
	f.messages = append(f.messages, map[string]any{
		"role": "assistant", "text": "Fresh answer after returning", "seat": "assistant",
		"ts": time.Now().UTC().Format(time.RFC3339),
	})
	f.mu.Unlock()

	shownAt := time.Now()
	if err := chromedp.Run(briefTab,
		page.BringToFront(),
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Fresh answer after returning')`, nil, chromedp.WithPollingTimeout(9*time.Second)),
	); err != nil {
		t.Fatalf("brief did not show saved answer after returning from hidden: %v", err)
	}
	if elapsed := time.Since(shownAt); elapsed > 10*time.Second {
		t.Fatalf("answer took %s after tab became visible, want <=10s", elapsed)
	}
}

// Story bcdd47b90ea8: a hanging read or send hits its time limit, reports that
// Bashy cannot be reached instead of staying at "Sending", and retries with the
// same message id.
func TestDOMChatHangingRequestAndRepeatedSend(t *testing.T) {
	// The paired phone uses the same page and the same reads and sends (A-267).
	views := []struct {
		name string
		view map[string]any
	}{{"computer", nil}, {"phone", map[string]any{"phone": true, "can_start": true, "chat_read": true, "chat_write": true}}}
	for _, v := range views {
		t.Run(v.name, func(t *testing.T) { hangingRequestAndRepeatedSend(t, v.view) })
	}
}

func hangingRequestAndRepeatedSend(t *testing.T, view map[string]any) {
	t.Run("hanging_read_recovers_within_10s", func(t *testing.T) {
		f := &stuckFixture{
			view:     view,
			seatLive: true,
			hangGets: 1, // first GET hangs forever until client aborts
			messages: []map[string]any{
				{"role": "assistant", "text": "Recovered after hang", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)},
			},
		}
		base, rootCtx := startStuckEnv(t, f)
		tab, cancel := chromedp.NewContext(rootCtx)
		defer cancel()

		start := time.Now()
		// Bring tab to front BEFORE navigating so visibilitychange does not
		// cancel the hanging GET: recovery must come from the AbortSignal timer.
		if err := chromedp.Run(tab,
			page.BringToFront(),
			chromedp.Navigate(base+"/today/"),
			chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Recovered after hang')`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		); err != nil {
			t.Fatalf("hanging read stopped chat: %v (abortedGets=%d)", err, f.abortedGets.Load())
		}
		if elapsed := time.Since(start); elapsed < 4*time.Second || elapsed > 10*time.Second {
			t.Fatalf("recovery took %s, want between 4s (timeout) and 10s", elapsed)
		}
		if f.abortedGets.Load() < 1 {
			t.Fatalf("expected hanging GET to be aborted by client timeout")
		}
	})

	t.Run("hanging_send_reports_unreachable_and_retries_same_id", func(t *testing.T) {
		f := &stuckFixture{
			view:     view,
			seatLive: true,
			messages: []map[string]any{
				{"role": "assistant", "text": "Ready", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)},
			},
		}
		base, rootCtx := startStuckEnv(t, f)
		tab, cancel := chromedp.NewContext(rootCtx)
		defer cancel()

		if err := chromedp.Run(tab,
			chromedp.Navigate(base+"/today/"),
			page.BringToFront(),
			chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Ready')`, nil, chromedp.WithPollingTimeout(6*time.Second)),
		); err != nil {
			t.Fatalf("initial load: %v", err)
		}

		// Now Bashy becomes unreachable (all chat requests hang).
		f.mu.Lock()
		f.hangAll = true
		f.mu.Unlock()

		if err := chromedp.Run(tab,
			typeChat("Send with retry"),
			clickStill(`#today-chat-send`),
			// First shows Sending, then times out and says it cannot reach Bashy instead of Sending.
			chromedp.Poll(`(()=>{const t=document.querySelector('#today-chat-list')?.innerText||'';return !t.includes('Sending…')&&t.includes('Could not reach Bashy')})()`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		); err != nil {
			var txt string
			_ = chromedp.Run(tab, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText||''`, &txt))
			t.Fatalf("expected unreachable message instead of Sending: %v\nCARD:\n%s", err, txt)
		}

		// Now Bashy is reachable again: the retry keeps the same message id and succeeds.
		f.mu.Lock()
		f.hangAll = false
		f.mu.Unlock()

		if err := chromedp.Run(tab,
			chromedp.Poll(`(()=>{const t=document.querySelector('#today-chat-list')?.innerText||'';return t.includes('Answer: Send with retry')&&!t.includes('Sending…')})()`, nil, chromedp.WithPollingTimeout(12*time.Second)),
		); err != nil {
			var txt string
			_ = chromedp.Run(tab, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText||''`, &txt))
			t.Fatalf("chat did not recover and deliver after Bashy came back: %v\nCARD:\n%s", err, txt)
		}

		f.mu.Lock()
		posts := append([]struct{ ID, Text string }(nil), f.posts...)
		f.mu.Unlock()
		if len(posts) < 2 {
			t.Fatalf("expected at least 2 send attempts (initial + retry), got %d: %+v", len(posts), posts)
		}
		if posts[0].ID == "" || posts[0].ID != posts[1].ID {
			t.Fatalf("retry did not keep message id: attempt1=%q attempt2=%q", posts[0].ID, posts[1].ID)
		}
	})
}
