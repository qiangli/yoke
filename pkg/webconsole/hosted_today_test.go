//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/webconsole/artifact"
)

func TestHostedTodayOffline(t *testing.T) {
	var phase, sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<div id="today-chat-slot" data-hosted="account"></div><script src="/chat.js"></script>`))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(artifact.TodayChat))
		case "/api/today/chat/messages":
			var q struct{ Op, Text, ID, Seat string }
			if r.Method != "POST" || r.Header.Get("X-Today-Account") != "account" || json.NewDecoder(r.Body).Decode(&q) != nil {
				http.Error(w, "invalid", 403)
				return
			}
			w.Header().Set("X-Today-Machine", "desk")
			w.Header().Set("X-Today-Computers", `[{"name":"desk","id":"desk"}]`)
			if phase.Load() < 3 {
				w.WriteHeader(503)
				json.NewEncoder(w).Encode(map[string]any{"error": []string{"Pair a computer", "Update this computer", "Waiting for computer"}[phase.Load()], "offline": phase.Load() == 2})
				return
			}
			if q.Op == "send" {
				if q.Text != "draft" || q.ID == "" || q.Seat != "assistant" {
					t.Error(q)
				}
				sends.Add(1)
			}
			json.NewEncoder(w).Encode(map[string]any{"needs_assistant": phase.Load() == 4, "seats": []any{map[string]string{"id": "assistant"}}, "messages": []any{map[string]string{"text": "<img src=x>", "role": "assistant"}}})
		}
	}))
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	browser, closeBrowser := chromedp.NewContext(alloc)
	defer closeBrowser()
	ctx, cancel := context.WithTimeout(browser, 20*time.Second)
	defer cancel()
	run := func(a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(s string) chromedp.Action {
		return chromedp.Poll(s, nil, chromedp.WithPollingTimeout(4*time.Second))
	}
	run(chromedp.Navigate(srv.URL), wait("document.body.innerText.includes('Pair a computer')"))
	phase.Store(1)
	run(chromedp.Click("#today-chat-retry", chromedp.ByQuery), wait("document.body.innerText.includes('Update this computer')"))
	phase.Store(2)
	run(chromedp.SendKeys("#today-chat-input", "draft", chromedp.ByQuery), chromedp.Click("#today-chat-send", chromedp.ByQuery), wait("document.body.innerText.includes('Waiting for computer')"))
	phase.Store(3)
	run(chromedp.Reload(), wait("document.body.innerText.includes('<img src=x>') && !document.querySelector('img') && !sessionStorage.length"))
	phase.Store(4)
	run(chromedp.Reload(), wait("document.body.innerText.includes('Choose an assistant')"))
	if sends.Load() != 1 {
		t.Fatal(sends.Load())
	}
}

// Words typed before any agent is shown belong to the agent that opens. They
// never replace a draft that agent already has, and sent words leave no copy.
func TestHostedTodayEarlyWords(t *testing.T) {
	const page = `<div id="today-chat-slot" data-hosted="account"></div><script src="/chat.js"></script>`
	var offline, hold atomic.Bool
	var sends atomic.Int32
	sent, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(page))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(artifact.TodayChat))
		case "/api/today/chat/messages":
			var q struct{ Op string }
			json.NewDecoder(r.Body).Decode(&q)
			if q.Op == "send" {
				if sends.Add(1) == 1 {
					close(sent)
				}
				if sends.Load() == 3 {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
			} else if hold.Load() {
				select {
				case <-sent:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("X-Today-Machine", "desk")
			w.Header().Set("X-Today-Computers", `[{"name":"desk","id":"desk"}]`)
			if offline.Load() {
				w.WriteHeader(503)
				w.Write([]byte(`{"error":"Waiting for computer","offline":true}`))
				return
			}
			w.Write([]byte(`{"seats":[{"id":"assistant"}],"messages":[{"text":"hello","role":"assistant"}]}`))
		}
	}))
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	browser, finish := chromedp.NewContext(alloc)
	defer finish()
	ctx, cancel := context.WithTimeout(browser, 30*time.Second)
	defer cancel()
	run := func(a ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(s string) chromedp.Action {
		return chromedp.Poll(s, nil, chromedp.WithPollingTimeout(4*time.Second))
	}
	typed := func(s string) chromedp.Action { return chromedp.SendKeys("#today-chat-input", s, chromedp.ByQuery) }
	kept := func(s string) chromedp.Action {
		return wait("document.body.innerText.includes('hello') && document.querySelector('#today-chat-input').value===" + s)
	}
	offline.Store(true)
	run(chromedp.Navigate(srv.URL), wait("document.body.innerText.includes('Waiting for computer')"), typed("early"))
	offline.Store(false)
	run(chromedp.Reload(), kept("'early'"), chromedp.Reload(), kept("'early'"))
	// The agent has a draft now; new early words are added under it.
	offline.Store(true)
	run(chromedp.Reload(), wait("document.body.innerText.includes('Waiting for computer')"), typed("more"))
	offline.Store(false)
	run(chromedp.Click("#today-chat-retry", chromedp.ByQuery), kept(`'early\nmore'`), chromedp.Reload(), kept(`'early\nmore'`),
		chromedp.Evaluate(`(()=>{const i=document.querySelector('#today-chat-input');i.value='';i.dispatchEvent(new Event('input',{bubbles:true}))})()`, nil),
		wait("!sessionStorage.length"))
	// Sent before the first answer names the computer: once, with no copy left.
	hold.Store(true)
	run(chromedp.Evaluate("localStorage.clear()", nil), chromedp.Reload(), typed("quick"), chromedp.Click("#today-chat-send", chromedp.ByQuery),
		// The agent opens at the next regular read, about four seconds later.
		chromedp.Poll("document.body.innerText.includes('hello')", nil, chromedp.WithPollingTimeout(9*time.Second)),
		kept("''"), wait("!sessionStorage.length"), chromedp.Reload(), kept("''"))
	if sends.Load() != 1 {
		t.Fatalf("sent %d times, want 1", sends.Load())
	}
	// A queued message goes out later; the agent's own draft stays kept meanwhile.
	hold.Store(false)
	run(typed("own"))
	offline.Store(true)
	run(chromedp.Reload(), wait("document.body.innerText.includes('Waiting for computer')"), typed("queued"),
		chromedp.Click("#today-chat-send", chromedp.ByQuery), wait("!!document.querySelector('.tc-failed')"))
	offline.Store(false)
	run(chromedp.Reload(), wait("document.body.innerText.includes('Sending')"),
		wait("Object.keys(sessionStorage).some(k=>k.startsWith('today.draft.')&&sessionStorage.getItem(k)==='own')"))
	close(release)
	run(wait("!document.body.innerText.includes('Sending')"), kept("'own'"), chromedp.Reload(), kept("'own'"))
	if sends.Load() != 3 {
		t.Fatalf("sent %d times, want 3", sends.Load())
	}
}

func TestHostedTodayComputer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<div id="today-chat-slot" data-hosted="account"></div><script src="/chat.js"></script>`))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(artifact.TodayChat))
		case "/api/today/chat/messages":
			w.Header().Set("X-Today-Computers", `[{"name":"desk","id":"one"},{"name":"work","id":"two"}]`)
			if r.Header.Get("X-Today-Machine") == "two" {
				w.Header().Set("X-Today-Machine", "two")
				w.WriteHeader(503)
				w.Write([]byte(`{"offline":true,"error":"Waiting for work"}`))
				return
			}
			w.Header().Set("X-Today-Machine", "one")
			w.Write([]byte(`{"messages":[{"text":"only on desk","role":"assistant"}]}`))
		}
	}))
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	browser, finish := chromedp.NewContext(alloc)
	defer finish()
	ctx, cancel := context.WithTimeout(browser, 16*time.Second)
	defer cancel()
	wait := func(s string) chromedp.Action {
		return chromedp.Poll(s, nil, chromedp.WithPollingTimeout(4*time.Second))
	}
	offline := `document.body.innerText.includes('Waiting for work')&&!document.body.innerText.includes('only on desk')&&document.querySelector('#today-chat-computer')?.value==='two'`
	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL),
		wait(`document.querySelector('#today-chat-computer')?.value==='one'&&document.body.innerText.includes('only on desk')`),
		chromedp.Evaluate(`(()=>{const s=document.querySelector('#today-chat-computer');s.value='two';s.dispatchEvent(new Event('change'))})()`, nil),
		wait(offline), chromedp.Reload(), wait(offline)); err != nil {
		t.Fatal(err)
	}
}

func TestHostedTodayPolling(t *testing.T) {
	times := make(chan time.Time, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<div id="today-chat-slot" data-hosted="account"></div><script src="/chat.js"></script>`))
		case "/chat.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Write([]byte(artifact.TodayChat))
		case "/api/today/chat/messages":
			times <- time.Now()
			w.Write([]byte(`{"working":true}`))
		}
	}))
	defer srv.Close()
	alloc, stop := chromedp.NewExecAllocator(t.Context(), browserOpts()...)
	defer stop()
	browser, finish := chromedp.NewContext(alloc)
	defer finish()
	ctx, cancel := context.WithTimeout(browser, 13*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Navigate(srv.URL)); err != nil {
		t.Fatal(err)
	}
	next := func() time.Time {
		select {
		case at := <-times:
			return at
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return time.Time{}
		}
	}
	start := next()
	if delay := next().Sub(start); delay < 3*time.Second || delay > 6*time.Second {
		t.Fatal(delay)
	}
}
