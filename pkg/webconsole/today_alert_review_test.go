// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestReviewAlert is Gita's review test for the chat alert: with two
// questions pending at load, removing the newer one must not sound for
// the older one, and a 401 must stop the light reads (one denied read,
// not a retry every poll).
func TestReviewAlert(t *testing.T) {
	fx := &alertFixture{}
	fx.phase.Store(5)
	var denied atomic.Int32
	base, ctx, _ := todayDOMEnv(t, "<html></html>", func(next http.Handler) http.Handler {
		serve := fx.wrap(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/sprint/needs" && fx.phase.Load() == 7 {
				denied.Add(1)
				w.WriteHeader(401)
				return
			}
			serve.ServeHTTP(w, r)
		})
	})
	run := func(a ...chromedp.Action) {
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatal(err)
		}
	}
	run(chromedp.Navigate(base+"/today/"), alertPoll(`!!document.querySelector('#today-chat-input')`), chromedp.Sleep(time.Second), chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown'));true`, nil))
	fx.phase.Store(1)
	var count int
	run(chromedp.Sleep(3500*time.Millisecond), chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert').dataset.sounds)`, &count))
	if count != 0 {
		t.Errorf("older pending question exposed after newer removed: %d sounds, want 0", count)
	}
	fx.phase.Store(7)
	run(chromedp.Sleep(7 * time.Second))
	if denied.Load() != 1 {
		t.Errorf("401 requests: %d, want one", denied.Load())
	}
}

func TestReviewFallingCount(t *testing.T) {
	fx := &alertFixture{}
	fx.phase.Store(5)
	base, ctx, _ := todayDOMEnv(t, "<html></html>", fx.wrap)
	run := func(a ...chromedp.Action) {
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatal(err)
		}
	}
	run(chromedp.EmulateViewport(390, 844), chromedp.Navigate(base+"/today/"), alertPoll(`!!document.querySelector('#today-chat-input')`), chromedp.Sleep(time.Second), chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown'));true`, nil))
	fx.phase.Store(6)
	var count int
	run(alertPoll(`document.querySelector('#today-chat-alert')?.innerText.includes('Third question?')`), chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert').dataset.sounds || 0)`, &count))
	if count != 1 {
		t.Errorf("two closed and a new third question shown: %d sounds, want 1", count)
	}
}

func TestReviewAlertRetryAndDenial(t *testing.T) {
	fx := &alertFixture{}
	var attempts, denied atomic.Int32
	base, ctx, _ := todayDOMEnv(t, "<html></html>", func(next http.Handler) http.Handler {
		serve := fx.wrap(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/sprint" {
				switch fx.phase.Load() {
				case 4:
					if attempts.Add(1) == 1 {
						w.Header().Set("Content-Type", "application/json")
						w.Write([]byte(`{"needs_you":[{"id":"stale","title":"Wrong question?"}]}`))
						return
					}
				case 6:
					denied.Add(1)
					w.WriteHeader(403)
					return
				}
			}
			serve.ServeHTTP(w, r)
		})
	})
	run := func(a ...chromedp.Action) {
		if err := chromedp.Run(ctx, a...); err != nil {
			t.Fatal(err)
		}
	}
	run(chromedp.EmulateViewport(1200, 844), chromedp.Navigate(base+"/today/"), alertPoll(`!!document.querySelector('#today-chat-input')`), chromedp.Sleep(time.Second), chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown'));true`, nil))
	fx.phase.Store(4)
	var sounds int
	run(alertPoll(`document.querySelector('#today-chat-alert')?.innerText.includes('Book the room?')`), chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert').dataset.sounds||0)`, &sounds))
	if attempts.Load() < 2 || sounds != 1 {
		t.Errorf("attempts %d sounds %d", attempts.Load(), sounds)
	}
	fx.phase.Store(6)
	run(chromedp.Sleep(7 * time.Second))
	if denied.Load() != 1 {
		t.Errorf("board 403 requests %d, want one", denied.Load())
	}
}
