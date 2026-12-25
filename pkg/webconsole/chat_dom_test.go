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
