// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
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
		chromedp.Click(`#today-chat-send`, chromedp.ByQuery),
		chromedp.Sleep(250*time.Millisecond),
		chromedp.Value(`#today-chat-input`, &draftAfterFail, chromedp.ByQuery),
		chromedp.Click(`#today-chat-retry`, chromedp.ByQuery),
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

// B1 phase 2 e2e: open Today, type a message, fake agent answers, answer is on
// the page; then a failing agent shows plain words and "Try again".
func TestTodayChatEndToEnd(t *testing.T) {
	var sent atomic.Bool
	var answered atomic.Bool
	var failNext atomic.Bool
	wrap := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/today/chat/messages" {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					if failNext.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						_, _ = w.Write([]byte(`{"ok":false,"error":"No assistant is set up yet. Ask your assistant app to set it up.","next":"bashy team init --json"}`))
						return
					}
					sent.Store(true)
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(`{"ok":true,"status":"sent","working":true}`))
					go func() {
						time.Sleep(150 * time.Millisecond)
						answered.Store(true)
					}()
					return
				}
				if !sent.Load() {
					_, _ = w.Write([]byte(`{"ok":true,"working":false,"messages":[]}`))
					return
				}
				if !answered.Load() {
					_, _ = w.Write([]byte(`{"ok":true,"working":true,"status":"Assistant is answering…","messages":[{"speaker":"You","role":"owner","text":"hello assistant"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"working":false,"messages":[{"speaker":"You","role":"owner","text":"hello assistant"},{"speaker":"Assistant","role":"assistant","text":"Hello! How can I help today?"}]}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	base, ctx, _ := todayDOMEnv(t, `<!doctype html><html><body><p>ok</p></body></html>`, wrap)
	var chatText, errState string
	var retryVisible bool
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/today/"),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery),
		chromedp.SendKeys(`#today-chat-input`, "hello assistant", chromedp.ByQuery),
		chromedp.Click(`#today-chat-send`, chromedp.ByQuery),
		chromedp.Poll(`document.querySelector('#today-chat-list')?.innerText.includes('Hello! How can I help today?')`, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(6*time.Second)),
		chromedp.Text(`#today-chat-list`, &chatText, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("e2e reply did not appear: %v", err)
	}
	if !strings.Contains(chatText, "Hello! How can I help today?") {
		t.Fatalf("expected assistant reply on page, got %q", chatText)
	}

	failNext.Store(true)
	if err := chromedp.Run(ctx,
		chromedp.SendKeys(`#today-chat-input`, "second try", chromedp.ByQuery),
		chromedp.Click(`#today-chat-send`, chromedp.ByQuery),
		chromedp.WaitVisible(`#today-chat-retry`, chromedp.ByQuery),
		chromedp.Text(`#today-chat-state`, &errState, chromedp.ByQuery),
		chromedp.Evaluate(`!document.querySelector('#today-chat-retry').hidden`, &retryVisible),
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errState, "No assistant is set up yet") || strings.Contains(errState, "bashy ") {
		t.Fatalf("expected plain setup message without command, got %q", errState)
	}
	if !retryVisible {
		t.Fatalf("expected Try again button visible on failing agent")
	}
}
