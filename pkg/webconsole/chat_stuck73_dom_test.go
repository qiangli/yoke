// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// listsFixture serves the chat read, /api/team and /meet/api/rooms with a
// chosen failure each; everything else goes to stuckFixture.
type listsFixture struct {
	stuckFixture
	lmu          sync.Mutex
	readMode     string // "", "cut"
	teamMode     string // "", "hang", "cut", "500", "401"
	roomsMode    string
	postDelay    time.Duration
	reads        atomic.Int32
	teamAborted  atomic.Int32
	roomsAborted atomic.Int32
}

func (f *listsFixture) modes() (string, string, string) {
	f.lmu.Lock()
	defer f.lmu.Unlock()
	return f.readMode, f.teamMode, f.roomsMode
}

func (f *listsFixture) set(read, team, rooms string) {
	f.lmu.Lock()
	f.readMode, f.teamMode, f.roomsMode = read, team, rooms
	f.lmu.Unlock()
}

// serveMode answers with the mode's failure, or body when the mode is "".
func serveMode(w http.ResponseWriter, r *http.Request, mode string, body any, aborted *atomic.Int32) {
	switch mode {
	case "hang":
		<-r.Context().Done()
		aborted.Add(1)
		return
	case "500":
		http.Error(w, "boom", http.StatusInternalServerError)
		return
	case "401":
		http.Error(w, "signed out", http.StatusUnauthorized)
		return
	}
	raw, _ := json.Marshal(body)
	w.Header().Set("Content-Type", "application/json")
	if mode == "cut" {
		// The body stops halfway: announced length, half written, closed.
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write(raw[:len(raw)/2])
		return
	}
	_, _ = w.Write(raw)
}

func (f *listsFixture) wrap(next http.Handler) http.Handler {
	inner := f.stuckFixture.wrap(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		read, team, rooms := f.modes()
		switch {
		case r.URL.Path == "/api/team":
			serveMode(w, r, team, map[string]any{"members": []any{map[string]any{"name": "Zed", "nick": "Zed"}}}, &f.teamAborted)
			return
		case r.URL.Path == "/meet/api/rooms" && r.Method == http.MethodGet:
			serveMode(w, r, rooms, []any{map[string]any{"id": "r1", "status": "open", "topic": "Plans", "chat_to": []string{"Zed"}}}, &f.roomsAborted)
			return
		case r.URL.Path == "/api/today/chat/messages" && r.Method == http.MethodGet:
			f.reads.Add(1)
			f.mu.Lock()
			msgs := append([]map[string]any(nil), f.messages...)
			f.mu.Unlock()
			var none atomic.Int32
			serveMode(w, r, read, map[string]any{
				"working": false, "can_start": true, "messages": msgs,
				"seats": []any{map[string]any{"id": "assistant", "name": "Ada", "live": true}},
			}, &none)
			return
		case r.URL.Path == "/api/today/chat/messages" && r.Method == http.MethodPost && f.postDelay > 0:
			time.Sleep(f.postDelay)
		}
		inner.ServeHTTP(w, r)
	})
}

func startListsEnv(t *testing.T, f *listsFixture) (string, context.Context) {
	t.Helper()
	stubFilterBoard(t)
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	opts := Options{Panels: []Panel{{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true}}}
	base, rootCtx, _ := domEnvWrapped(t, opts, f.wrap)
	if err := chromedp.Run(rootCtx, chromedp.Navigate("about:blank")); err != nil {
		t.Fatal(err)
	}
	return base, rootCtx
}

const (
	jsHasZed  = `(document.querySelector('#today-chat-people')?.textContent||'').includes('Zed')`
	jsHasRoom = `!!document.querySelector('#today-chat-people [data-room="r1"]')`
	jsList    = `(document.querySelector('#today-chat-list')?.innerText||'')`
)

// Story bcdd47b90ea8 (review HOLD, points 2 and 3): reads that fail, end by
// time or stop halfway keep the last good people, rooms and messages; only a
// true 401/403 clears. The saved answer shows within 10 s even while team and
// rooms hang, because they are read after the conversation is drawn.
func TestDOMChatReadsKeepLastGoodLists(t *testing.T) {
	f := &listsFixture{}
	f.seatLive = true
	f.messages = []map[string]any{{"role": "assistant", "text": "First answer", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)}}
	base, rootCtx := startListsEnv(t, f)
	tab, cancel := chromedp.NewContext(rootCtx)
	defer cancel()
	card := func() string {
		var s string
		_ = chromedp.Run(tab, chromedp.Evaluate(`document.querySelector('#today-chat-card')?.innerText||''`, &s))
		return s
	}
	poll := func(what, js string, d time.Duration) {
		t.Helper()
		if err := chromedp.Run(tab, chromedp.Poll(js, nil, chromedp.WithPollingTimeout(d))); err != nil {
			t.Fatalf("%s: %v\nCARD:\n%s", what, err, card())
		}
	}
	// hideShow makes the chat read again, as a tab coming back does.
	hideShow := func() {
		t.Helper()
		if err := chromedp.Run(rootCtx, page.BringToFront()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		if err := chromedp.Run(tab, page.BringToFront()); err != nil {
			t.Fatal(err)
		}
	}
	still := func(what string) {
		t.Helper()
		var ok bool
		if err := chromedp.Run(tab, chromedp.Evaluate(jsHasZed+`&&`+jsHasRoom, &ok)); err != nil || !ok {
			t.Fatalf("%s: people or rooms were emptied (err=%v)\nCARD:\n%s", what, err, card())
		}
	}
	if err := chromedp.Run(tab, chromedp.Navigate(base+"/today/"), page.BringToFront()); err != nil {
		t.Fatal(err)
	}
	poll("first load", jsList+`.includes('First answer')&&`+jsHasZed+`&&`+jsHasRoom, 8*time.Second)

	// 1. Team and rooms hang; the answer saved meanwhile shows within 10 s.
	f.set("", "hang", "hang")
	f.mu.Lock()
	f.messages = append(f.messages, map[string]any{"role": "assistant", "text": "Answer while lists hang", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)})
	f.mu.Unlock()
	shown := time.Now()
	hideShow()
	poll("saved answer while team and rooms hang", jsList+`.includes('Answer while lists hang')`, 10*time.Second)
	if d := time.Since(shown); d > 10*time.Second {
		t.Fatalf("saved answer took %s, want <= 10s", d)
	}
	deadline := time.Now().Add(9 * time.Second)
	for time.Now().Before(deadline) && (f.teamAborted.Load() == 0 || f.roomsAborted.Load() == 0) {
		time.Sleep(100 * time.Millisecond)
	}
	if f.teamAborted.Load() == 0 || f.roomsAborted.Load() == 0 {
		t.Fatalf("team and rooms reads did not end by time: team=%d rooms=%d", f.teamAborted.Load(), f.roomsAborted.Load())
	}
	time.Sleep(500 * time.Millisecond)
	still("after team and rooms ended by time")

	// 2. Team answers 500, rooms stop halfway: the lists stay.
	f.set("", "500", "cut")
	before := f.reads.Load()
	hideShow()
	for i := 0; i < 50 && f.reads.Load() == before; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(1500 * time.Millisecond)
	still("after team 500 and rooms cut halfway")

	// 3. The main read stops halfway: not an empty chat, lists stay.
	f.set("cut", "", "")
	hideShow()
	poll("cut main read reports it", `(document.querySelector('#today-chat-state')?.textContent||'').includes('Could not reach Bashy')`, 8*time.Second)
	poll("messages kept after a cut main read", jsList+`.includes('Answer while lists hang')&&`+jsList+`.includes('First answer')`, 2*time.Second)
	still("after a cut main read")

	// 4. A true 401 clears, as before.
	f.set("", "401", "401")
	hideShow()
	poll("401 clears people and rooms", `!(`+jsHasZed+`)&&!(`+jsHasRoom+`)`, 8*time.Second)
}

// Story bcdd47b90ea8 (review HOLD, point 4): after a successful direct send a
// draft the owner changed while it was sending stays in the box.
func TestDOMChatChangedDraftStaysAfterSend(t *testing.T) {
	f := &listsFixture{postDelay: 1500 * time.Millisecond}
	f.seatLive = true
	f.messages = []map[string]any{{"role": "assistant", "text": "Ready", "seat": "assistant", "ts": time.Now().UTC().Format(time.RFC3339)}}
	base, rootCtx := startListsEnv(t, f)
	tab, cancel := chromedp.NewContext(rootCtx)
	defer cancel()
	var value string
	if err := chromedp.Run(tab,
		chromedp.Navigate(base+"/today/"), page.BringToFront(),
		chromedp.Poll(jsList+`.includes('Ready')`, nil, chromedp.WithPollingTimeout(8*time.Second)),
		typeChat("First words"),
		clickStill(`#today-chat-send`),
		chromedp.Poll(jsList+`.includes('Sending…')`, nil, chromedp.WithPollingTimeout(3*time.Second)),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='Second thought';i.dispatchEvent(new Event('input',{bubbles:true}));return true})()`, nil),
		chromedp.Poll(jsList+`.includes('Answer: First words')&&!`+jsList+`.includes('Sending…')`, nil, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate(`document.querySelector('#today-chat-input').value`, &value),
	); err != nil {
		t.Fatal(err)
	}
	if value != "Second thought" {
		t.Fatalf("changed draft after send = %q, want %q", value, "Second thought")
	}
	f.mu.Lock()
	n := len(f.posts)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("send posted %d times, want 1", n)
	}
}
