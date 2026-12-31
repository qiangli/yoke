// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// alertFixture serves the two Needs reads the chat alert uses (the light
// count and the full board) from a test phase, and records answers.
type alertFixture struct {
	phase  atomic.Int32 // 0 none, 1 new asking, 2 old at load, 3 report only, 4 second asking, 5 two asking, 6 third asking, 7 denied
	shown  atomic.Value // the questions the chat last said it has drawn
	mu     sync.Mutex
	posted []string
}

func (f *alertFixture) board() map[string]any {
	ask1 := map[string]any{"id": "alert-need-1", "short": "alertnee", "kind": "decision",
		"title": "Ship the fix?", "description": "Ship the fix?", "state": "open",
		"urgency": "high", "age_seconds": 5,
		"options":   []any{map[string]any{"id": "yes", "name": "Yes, ship it"}, map[string]any{"id": "no", "name": "Not yet"}},
		"recommend": "yes"}
	ask2 := map[string]any{"id": "alert-need-2", "short": "alertne2", "kind": "decision",
		"title": "Book the room?", "description": "Book the room?", "state": "open",
		"urgency": "high", "age_seconds": 2,
		"options":   []any{map[string]any{"id": "yes", "name": "Yes, book it"}},
		"recommend": "yes"}
	switch f.phase.Load() {
	case 6:
		ask1["id"], ask1["title"], ask1["description"] = "alert-need-3", "Third question?", "Third question?"
		fallthrough
	case 1, 2:
		return map[string]any{"needs_you": []any{ask1}, "can_answer": true}
	case 3:
		rep := map[string]any{"id": "alert-report-1", "short": "alertrep", "kind": "report",
			"title": "Nightly summary", "state": "open", "urgency": "low", "age_seconds": 9, "report": true}
		return map[string]any{"needs_you": []any{rep}, "can_answer": true}
	case 4:
		return map[string]any{"needs_you": []any{ask2}, "can_answer": true}
	case 5:
		return map[string]any{"needs_you": []any{ask1, ask2}, "can_answer": true}
	default:
		return map[string]any{"needs_you": []any{}, "can_answer": true}
	}
}

func (f *alertFixture) light() map[string]any {
	switch f.phase.Load() {
	case 6:
		return map[string]any{"count": 1, "approvals": 1, "newest_approval": map[string]any{"id": "alert-need-3"}}
	case 1, 2:
		return map[string]any{"count": 1, "approvals": 1, "severity": "red", "newest_approval": map[string]any{"id": "alert-need-1", "title": "Ship the fix?"}}
	case 4:
		return map[string]any{"count": 1, "approvals": 1, "severity": "red", "newest_approval": map[string]any{"id": "alert-need-2", "title": "Book the room?"}}
	case 5:
		return map[string]any{"count": 2, "approvals": 2, "severity": "red", "newest_approval": map[string]any{"id": "alert-need-2", "title": "Book the room?"}}
	default:
		return map[string]any{"count": 0, "approvals": 0, "severity": "none"}
	}
}

func (f *alertFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/today/chat/messages" && r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"needs_assistant": false, "can_start": true, "assistant_name": "Silas",
				"seats":    []any{map[string]any{"id": "assistant", "live": true, "name": "Silas"}},
				"messages": []any{map[string]any{"role": "assistant", "text": "Good morning"}}})
		case r.URL.Path == "/api/today/chat/messages":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.URL.Path == "/api/today/chat/projects":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/api/today/chat/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"seat":"assistant"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/sprint/needs":
			f.shown.Store(r.URL.Query().Get("shown"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.light())
		case r.Method == http.MethodGet && r.URL.Path == "/api/sprint":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.board())
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/sprint/needs/"):
			f.mu.Lock()
			f.posted = append(f.posted, r.URL.Path)
			f.mu.Unlock()
			f.phase.Store(0)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"ok"}`))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func alertPoll(expr string) chromedp.Action {
	return chromedp.Poll(expr, nil, chromedp.WithPollingInterval(100*time.Millisecond), chromedp.WithPollingTimeout(15*time.Second))
}

// A-183: with only the chat open at phone width, a newly waiting question
// appears above the chat input with its answer buttons, and answering
// there removes it.
func TestTodayChatAlertShowsAndAnswers(t *testing.T) {
	fx := &alertFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		// Only the chat open: close the page beside it (best effort; the
		// alert lives in the card either way).
		chromedp.Evaluate(`document.querySelector('#today-chat-hide-page')?.click(); true`, nil),
		chromedp.Sleep(600*time.Millisecond),
		alertPoll(`!document.querySelector('#today-chat-alert') || document.querySelector('#today-chat-alert').hidden`),
		// The person touches the page, then the question arrives.
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); navigator.vibrate = () => { window.__vibrated = (window.__vibrated || 0) + 1; return true; }; true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if got := fx.shown.Load(); got != "" {
		t.Fatalf("the chat says it has drawn %q before any question", got)
	}
	fx.phase.Store(1)
	var sounds, vibrated int
	var above bool
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Ship the fix?'); })()`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
		chromedp.Evaluate(`window.__vibrated || 0`, &vibrated),
		chromedp.Evaluate(`(() => { const a = document.querySelector('#today-chat-alert')?.getBoundingClientRect(), i = document.querySelector('#today-chat-input')?.getBoundingClientRect(), c = document.querySelector('#today-chat-card')?.getBoundingClientRect(); return !!a && !!i && !!c && a.bottom <= i.top + 24 && a.left >= c.left && a.right <= c.right + 1; })()`, &above),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 1 {
		t.Errorf("sounds = %d, want 1 for the new question after a touch", sounds)
	}
	// The desktop shows no notice for a question the chat has drawn (A-229).
	for end := time.Now().Add(5 * time.Second); fx.shown.Load() != "alert-need-1"; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the chat drew the question and named %q", fx.shown.Load())
		}
	}
	if vibrated < 1 {
		t.Errorf("vibrations = %d, want at least 1 where the browser has it", vibrated)
	}
	if !above {
		t.Errorf("chat alert is not one line above the input inside the chat card")
	}
	// Answering in the alert uses the existing endpoint and the line leaves.
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`document.querySelector('#today-chat-alert .acts button, #today-chat-alert button')?.click(); true`, nil),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !a || a.hidden || !a.innerText.includes('Ship the fix?'); })()`),
	); err != nil {
		t.Fatal(err)
	}
	fx.mu.Lock()
	posted := append([]string(nil), fx.posted...)
	fx.mu.Unlock()
	if len(posted) != 1 || !strings.HasPrefix(posted[0], "/api/sprint/needs/alert-need-1") {
		t.Errorf("posted = %v, want one answer for alert-need-1", posted)
	}
	assertNoJSErrors(t, "chat alert answer", errs())
}

// A-184: no sound for what already waits at load or for a report, sound
// once for a new question, and the remembered off choice silences the next.
func TestTodayChatAlertSound(t *testing.T) {
	fx := &alertFixture{}
	fx.phase.Store(2) // already waiting when the page loads
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	var sounds int
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
		chromedp.Sleep(4*time.Second), // at least one alert poll
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 0 {
		t.Fatalf("sounds = %d for a question already waiting at load, want 0", sounds)
	}
	// A report (no decision) makes no sound and shows no alert line.
	fx.phase.Store(3)
	if err := chromedp.Run(ctx, chromedp.Sleep(4*time.Second),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 0 {
		t.Fatalf("sounds = %d for a report, want 0", sounds)
	}
	fx.phase.Store(1)
	if err := chromedp.Run(ctx, alertPoll(`document.querySelector('#today-chat-alert')?.innerText.includes('Ship the fix?')`), chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert').dataset.sounds||0)`, &sounds)); err != nil {
		t.Fatal(err)
	}
	if sounds != 0 {
		t.Errorf("old ID after empty read sounded %d times", sounds)
	}
	// A new question sounds once; turning sound off is remembered and the
	// next new question stays silent.
	fx.phase.Store(6)
	if err := chromedp.Run(ctx,
		alertPoll(`document.querySelector('#today-chat-alert')?.innerText.includes('Third question?') && Number(document.querySelector('#today-chat-alert').dataset.sounds) === 1`),
		chromedp.Evaluate(`navigator.vibrate=()=>{window.__muted=true}; document.querySelector('#today-chat-sound')?.click(); true`, nil),
		alertPoll(`localStorage.getItem('today.chat.sound') === 'off'`),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(4)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Book the room?'); })()`),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
	); err != nil {
		t.Fatal(err)
	}
	var muted bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`!!window.__muted`, &muted)); err != nil || muted {
		t.Fatalf("muted vibration %v, error %v", muted, err)
	}
	if sounds != 1 {
		t.Errorf("sounds = %d with sound off, want still 1", sounds)
	}
	assertNoJSErrors(t, "chat alert sound", errs())
}

// Two questions arriving between two reads each sound once: the board
// read that finds both must not lose the older one's sound.
func TestTodayChatAlertTwoArrivals(t *testing.T) {
	fx := &alertFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Sleep(600*time.Millisecond),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(5)
	var sounds int
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Book the room?'); })()`),
		alertPoll(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0) === 2`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 2 {
		t.Errorf("sounds = %d for two arrivals between reads, want 2", sounds)
	}
	assertNoJSErrors(t, "chat alert two arrivals", errs())
}

// A-183/A-184 at desktop width: the same arrival shows above the input
// inside the card and sounds once after a touch.
func TestTodayChatAlertDesktopWidth(t *testing.T) {
	fx := &alertFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1200, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Sleep(600*time.Millisecond),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(1)
	var sounds int
	var above bool
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Ship the fix?'); })()`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
		chromedp.Evaluate(`(() => { const a = document.querySelector('#today-chat-alert')?.getBoundingClientRect(), i = document.querySelector('#today-chat-input')?.getBoundingClientRect(), c = document.querySelector('#today-chat-card')?.getBoundingClientRect(); return !!a && !!i && !!c && a.bottom <= i.top + 24 && a.left >= c.left && a.right <= c.right + 1; })()`, &above),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 1 {
		t.Errorf("sounds = %d at desktop width, want 1 for the new question after a touch", sounds)
	}
	if !above {
		t.Errorf("chat alert is not one line above the input inside the chat card at desktop width")
	}
	assertNoJSErrors(t, "chat alert desktop", errs())
}

// A-183: a question that was already open when the page loads shows above the
// chat input too, without a sound. An owner opens the phone after the question
// was asked, and can keep the Needs you list turned off.
func TestTodayChatAlertOpenAtLoad(t *testing.T) {
	fx := &alertFixture{}
	fx.phase.Store(2)
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	var sounds int
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		chromedp.Evaluate(`localStorage.setItem('bashy.apps.config', JSON.stringify({showNeeds: false})); sessionStorage.setItem('bashy.look', JSON.stringify({showNeeds: false})); true`, nil),
		chromedp.Reload(),
		alertPoll(`document.body.classList.contains('no-needs')`),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Ship the fix?') && !!a.querySelector('.acts button'); })()`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert').dataset.sounds || 0)`, &sounds),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 0 {
		t.Errorf("sounds = %d, want none for a question open at load", sounds)
	}
	assertNoJSErrors(t, "chat alert at load", errs())
}
