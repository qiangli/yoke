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
