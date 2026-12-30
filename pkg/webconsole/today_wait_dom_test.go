// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// waitFixture serves the two Needs reads with terminal waits in the
// board, the way today_waits.go builds them, and records answers.
type waitFixture struct {
	phase  atomic.Int32 // 0 none, 1 choice, 2 yes/no, 3 free, 4 quiet, 5 sign-in, 6 permission, 7 choice read-only
	reads  atomic.Int32
	mu     sync.Mutex
	posted []string
	bodies []string
}

// waitAlertPrimed waits out the chat's first alert poll (immediate, then
// every 3s) against the empty board, so a wait stored afterwards is a
// new arrival, not one already waiting at load.
func waitAlertPrimed(t *testing.T, fx *waitFixture) {
	t.Helper()
	time.Sleep(4 * time.Second)
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if fx.reads.Load() >= 2 {
			return
		}
	}
	t.Fatal("the first alert poll never read the board")
}

func (f *waitFixture) need() map[string]any {
	base := map[string]any{"short": "wait0001", "kind": "waiting", "state": "open", "urgency": "high", "age_seconds": 5, "session_key": "key1"}
	switch f.phase.Load() {
	case 1, 7:
		m := map[string]any{"id": "wait-key1-fp0001", "title": "Silas waits for your answer", "description": "Choose a model:", "wait_kind": "choice",
			"options": []any{map[string]any{"id": "1", "name": "Alpha"}, map[string]any{"id": "2", "name": "Beta"}}}
		for k, v := range base {
			m[k] = v
		}
		return m
	case 2:
		m := map[string]any{"id": "wait-key1-fp0002", "title": "Silas waits for your answer", "description": "Continue with this plan?", "wait_kind": "yesno",
			"options": []any{map[string]any{"id": "1", "name": "Yes"}, map[string]any{"id": "2", "name": "No"}}}
		for k, v := range base {
			m[k] = v
		}
		return m
	case 3:
		m := map[string]any{"id": "wait-key1-fp0003", "title": "Silas waits for your answer", "description": "How should I name the new file?", "wait_kind": "free"}
		for k, v := range base {
			m[k] = v
		}
		return m
	case 4:
		m := map[string]any{"id": "wait-key1-quiet1", "title": "Silas has been quiet for 3 minutes; look at its terminal", "wait_kind": "quiet"}
		for k, v := range base {
			m[k] = v
		}
		return m
	case 5:
		m := map[string]any{"id": "wait-key1-fp0005", "title": "Silas needs a sign-in", "wait_kind": "signin"}
		for k, v := range base {
			m[k] = v
		}
		return m
	case 8:
		base["id"], base["title"], base["description"], base["wait_kind"] = "wait-key1-claude", "Agent waits for your answer", "Do you want to proceed?", "permission"
		return base
	case 6:
		m := map[string]any{"id": "wait-key1-fp0006", "title": "Silas waits for your answer", "description": "Do you want to run this command?", "wait_kind": "permission"}
		for k, v := range base {
			m[k] = v
		}
		return m
	}
	return nil
}

func (f *waitFixture) board() map[string]any {
	if n := f.need(); n != nil {
		return map[string]any{"needs_you": []any{n}, "can_answer": f.phase.Load() != 7}
	}
	return map[string]any{"needs_you": []any{}, "can_answer": true}
}

func (f *waitFixture) light() map[string]any {
	if n := f.need(); n != nil {
		return map[string]any{"count": 1, "approvals": 1, "severity": "red", "newest_approval": map[string]any{"id": n["id"], "title": n["title"]}}
	}
	return map[string]any{"count": 0, "approvals": 0, "severity": "none"}
}

func (f *waitFixture) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/today/chat/messages" && r.Method == http.MethodGet:
			if f.phase.Load() == 8 {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"can_terminal":true,"seats":[{"id":"assistant","name":"Agent","live":true,"session_key":"key1","terminal":{"watch":true}}],"messages":[]}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"needs_assistant": false, "can_start": true, "assistant_name": "Silas",
				"seats":    []any{map[string]any{"id": "assistant", "live": true, "name": "Silas"}},
				"messages": []any{map[string]any{"role": "assistant", "text": "Good morning"}}})
		case r.URL.Path == "/api/today/chat/messages", r.URL.Path == "/api/today/chat/projects", r.URL.Path == "/api/today/chat/session":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/sprint/needs":
			f.reads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.light())
		case r.Method == http.MethodGet && r.URL.Path == "/api/sprint":
			f.reads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(f.board())
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/sprint/needs/"):
			b, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.posted = append(f.posted, r.URL.Path)
			f.bodies = append(f.bodies, string(b))
			f.mu.Unlock()
			f.phase.Store(0)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answered":true}`))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (f *waitFixture) answers() (paths, bodies []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.posted...), append([]string(nil), f.bodies...)
}

func TestTodayWaitChoiceShowsAndAnswers(t *testing.T) {
	fx := &waitFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`document.querySelector('#today-chat-hide-page')?.click(); true`, nil),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	waitAlertPrimed(t, fx)
	fx.phase.Store(1)
	var sounds int
	var above bool
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Silas waits for your answer') && a.innerText.includes('Choose a model:'); })()`),
		alertPoll(`[...document.querySelectorAll('#today-chat-alert button')].some(b => b.innerText === 'Beta')`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
		chromedp.Evaluate(`(() => { const a = document.querySelector('#today-chat-alert')?.getBoundingClientRect(), i = document.querySelector('#today-chat-input')?.getBoundingClientRect(), c = document.querySelector('#today-chat-card')?.getBoundingClientRect(); return !!a && !!i && !!c && a.bottom <= i.top + 24 && a.left >= c.left && a.right <= c.right + 1; })()`, &above),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 1 {
		t.Errorf("sounds = %d, want 1: the wait is one Needs you entry the alert announces", sounds)
	}
	if !above {
		t.Errorf("wait line is not above the input inside the chat card at 390")
	}
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`[...document.querySelectorAll('#today-chat-alert button')].find(b => b.innerText === 'Beta')?.click(); true`, nil),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !a || a.hidden || !a.innerText.includes('Choose a model:'); })()`),
	); err != nil {
		t.Fatal(err)
	}
	paths, bodies := fx.answers()
	if len(paths) != 1 || !strings.HasPrefix(paths[0], "/api/sprint/needs/wait-key1-fp0001") || !strings.Contains(bodies[0], `"option":"2"`) {
		t.Errorf("answers = %v %v, want one Beta answer for the shown prompt", paths, bodies)
	}
	assertNoJSErrors(t, "wait choice", errs())
}

// A-190 at desktop width: the same wait shows above the input and sounds once.
func TestTodayWaitDesktopWidth(t *testing.T) {
	fx := &waitFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1200, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	waitAlertPrimed(t, fx)
	fx.phase.Store(1)
	var sounds int
	var above bool
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Choose a model:'); })()`),
		chromedp.Evaluate(`Number(document.querySelector('#today-chat-alert')?.dataset.sounds || 0)`, &sounds),
		chromedp.Evaluate(`(() => { const a = document.querySelector('#today-chat-alert')?.getBoundingClientRect(), i = document.querySelector('#today-chat-input')?.getBoundingClientRect(), c = document.querySelector('#today-chat-card')?.getBoundingClientRect(); return !!a && !!i && !!c && a.bottom <= i.top + 24 && a.left >= c.left && a.right <= c.right + 1; })()`, &above),
	); err != nil {
		t.Fatal(err)
	}
	if sounds != 1 || !above {
		t.Errorf("at 1200: sounds=%d above=%v, want 1 and the line above the input", sounds, above)
	}
	assertNoJSErrors(t, "wait desktop", errs())
}

// A-191: a yes/no prompt offers its two buttons; a free prompt offers
// one text field whose words are sent as the answer.
func TestTodayWaitYesNoAndFree(t *testing.T) {
	fx := &waitFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	waitAlertPrimed(t, fx)
	fx.phase.Store(2)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Continue with this plan?'); })()`),
		chromedp.Evaluate(`[...document.querySelectorAll('#today-chat-alert button')].find(b => b.innerText === 'Yes')?.click(); true`, nil),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !a || a.hidden; })()`),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(3)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('How should I name the new file?') && !!a.querySelector('input[type=text]'); })()`),
		chromedp.Evaluate(`(() => { const i = document.querySelector('#today-chat-alert input[type=text]'); i.value = 'notes.txt'; [...document.querySelectorAll('#today-chat-alert button')].find(b => b.innerText === 'Send')?.click(); return true; })()`, nil),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !a || a.hidden; })()`),
	); err != nil {
		t.Fatal(err)
	}
	paths, bodies := fx.answers()
	if len(paths) != 2 || !strings.Contains(bodies[0], `"option":"1"`) || !strings.Contains(bodies[1], `"text":"notes.txt"`) {
		t.Errorf("answers = %v %v, want a Yes answer then the typed file name", paths, bodies)
	}
	assertNoJSErrors(t, "wait yes/no and free", errs())
}

// A-193: a long quiet shows no guessed question — one Open terminal
// button, which asks the chat for that agent's terminal and types nothing.
func TestTodayWaitQuietOpensTerminal(t *testing.T) {
	fx := &waitFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`window.__opened = ''; document.addEventListener('today-wait-open', e => { window.__opened = e.detail.session; }); window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	waitAlertPrimed(t, fx)
	fx.phase.Store(4)
	var opened string
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('has been quiet for 3 minutes'); })()`),
		alertPoll(`[...document.querySelectorAll('#today-chat-alert button')].filter(b => b.innerText === 'Open terminal').length === 1 && ![...document.querySelectorAll('#today-chat-alert button')].some(b => ['Alpha','Beta','Yes','No','Send'].includes(b.innerText))`),
		chromedp.Evaluate(`document.querySelector('#today-chat-alert [data-wait-open]')?.click(); true`, nil),
		alertPoll(`window.__opened === 'key1'`),
		chromedp.Evaluate(`window.__opened`, &opened),
	); err != nil {
		t.Fatal(err)
	}
	if paths, _ := fx.answers(); len(paths) != 0 {
		t.Errorf("opening the terminal typed answers: %v", paths)
	}
	assertNoJSErrors(t, "wait quiet", errs())
}

// A-194 in the page: a sign-in and a permission question get no answer
// buttons (only the terminal), and a reader who may not answer gets
// no buttons at all. (Server-side refusal and quoted screens are in
// TestTodayWaitAnswerRechecksScreen and the agentpty wait tests.)
func TestTodayWaitSafetyNoSecretsNoPermissionButtons(t *testing.T) {
	fx := &waitFixture{}
	base, ctx, errs := todayDOMEnv(t, `<!doctype html><html><body><p>feed</p></body></html>`, fx.wrap)
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/today/"),
		alertPoll(`!!document.querySelector('#today-chat-input')`),
		chromedp.Evaluate(`window.dispatchEvent(new PointerEvent('pointerdown', {bubbles: true})); document.querySelector('#today-chat-input')?.focus(); true`, nil),
	); err != nil {
		t.Fatal(err)
	}
	waitAlertPrimed(t, fx)
	fx.phase.Store(5)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('needs a sign-in') && a.innerText.includes('A sign-in is needed.'); })()`),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); const btns = [...a.querySelectorAll('button')].map(b => b.innerText); return btns.length === 1 && btns[0] === 'Open terminal' && !a.querySelector('input'); })()`),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(6)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Do you want to run this command?'); })()`),
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); const btns = [...a.querySelectorAll('button')].map(b => b.innerText); return btns.length === 1 && btns[0] === 'Open terminal'; })()`),
	); err != nil {
		t.Fatal(err)
	}
	fx.phase.Store(7)
	if err := chromedp.Run(ctx,
		alertPoll(`(() => { const a = document.querySelector('#today-chat-alert'); return !!a && !a.hidden && a.innerText.includes('Choose a model:') && a.innerText.includes('Alpha'); })()`),
		alertPoll(`document.querySelectorAll('#today-chat-alert .acts button').length === 0`),
	); err != nil {
		t.Fatal(err)
	}
	if paths, _ := fx.answers(); len(paths) != 0 {
		t.Errorf("a read-only or terminal-only wait was answered: %v", paths)
	}
	assertNoJSErrors(t, "wait safety", errs())
}

func TestTodayWaitClaudePermission(t *testing.T) {
	for _, width := range []int64{390, 1200} {
		fx := &waitFixture{}
		fx.phase.Store(8)
		base, ctx, errs := todayDOMEnv(t, "<html></html>", fx.wrap)
		if err := chromedp.Run(ctx, chromedp.EmulateViewport(width, 844), chromedp.Navigate(base+"/today/"),
			alertPoll(`document.querySelector('#today-chat-alert')?.innerText.includes('Do you want to proceed?') && !document.querySelector('#today-chat-terminal').hidden`),
			alertPoll(`document.querySelectorAll('#today-chat-alert button').length===1 && document.querySelector('#today-chat-alert button').innerText==='Open terminal' && !Number(document.querySelector('#today-chat-alert').dataset.sounds)`),
			chromedp.Evaluate(`window.watchAgentTerminal=(_,key)=>{window.__watched=key;return {close(){},hide(){}}};document.querySelector('#today-chat-alert button').click();true`, nil),
			alertPoll(`window.__watched==='key1'`)); err != nil {
			t.Fatalf("width %d: %v", width, err)
		}
		if paths, _ := fx.answers(); len(paths) != 0 {
			t.Fatal(paths)
		}
		assertNoJSErrors(t, "Claude permission", errs())
	}
}
