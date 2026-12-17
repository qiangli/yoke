//go:build verifydom

package webconsole

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
)

// The Needs-you alert leads the board: a loopback reader sees each request
// and the shell line that answers it, and no buttons.
func TestDOMSprintNeedsYouReadOnly(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	t.Setenv("BASHY_AGENT", "mgr-741") // the asker: the row carries a chat link to it
	raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}, Recommend: "ship", Risk: []string{"deploy"}})
	base, ctx, errs := domEnvWrapped(t, Options{}, nil)
	var text, box string
	var buttons int
	var icon []float64
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`bashy-needs[data-severity]`, chromedp.ByQuery),
		chromedp.Text(`bashy-needs`, &box, chromedp.ByQuery),
		// The list lives in the planning panel, opened from the one box.
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need`, chromedp.ByQuery),
		chromedp.Text(`#bd-needs`, &text, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelectorAll("#bd-needs button").length`, &buttons),
		chromedp.Evaluate(`(() => { const s = document.querySelector("#bd-needs .conversation-link svg");
			if (!s) return [];
			const r = s.getBoundingClientRect(); return [r.width, r.height]; })()`, &icon),
	); err != nil {
		t.Fatal(err)
	}
	// The chat icon was styled only inside sprint cards, so here it filled
	// the row: a giant icon in the alert.
	if len(icon) != 2 || icon[0] == 0 || icon[0] > 24 || icon[1] > 24 {
		t.Errorf("Needs-you chat icon size = %v, want a rendered icon at most 24px square", icon)
	}
	if !strings.Contains(text, "Needs you (1)") || !strings.Contains(text, "Ship the check-in hotfix?") ||
		!strings.Contains(text, "bashy approve allow") || !strings.Contains(text, "risk deploy") {
		t.Errorf("alert text = %q", text)
	}
	if buttons != 0 {
		t.Errorf("a reader who cannot answer was offered %d buttons", buttons)
	}
	// The overview shows ONE box: count, severity word, line, one action.
	// (The count and line come from the host's agenda record, so only the
	// shape is asserted here; TestBoardOverviewCarriesNeedsSummary pins them.)
	low := strings.ToLower(box)
	if !strings.Contains(box, "Plan with me") || !(strings.Contains(low, "urgent") ||
		strings.Contains(low, "waiting") || strings.Contains(low, "low")) {
		t.Errorf("needs box text = %q", box)
	}
	assertNoJSErrors(t, "needs read-only", errs())
}

// A viewer the server says can answer gets one button per option, the
// recommendation marked, and a click posts that option.
func TestDOMSprintNeedsYouAnswerButtons(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Review the lifted specs",
		Options: []ask.ApprovalOption{{ID: "accept", Name: "Accept"}, {ID: "rework", Name: "Rework"}}, Recommend: "accept"})
	var mu sync.Mutex
	var posted []map[string]any
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream":
				// The stream carries the same patched board the poll
				// case below serves; once the answer is posted, one diff
				// removes that request, as the server's stream would.
				v := boardMapThrough(next, req)
				v["can_answer"] = true
				mu.Lock()
				if len(posted) > 0 {
					v["needs_you"] = []any{}
				}
				mu.Unlock()
				writeStreamSnapshot(w, v)
				fl, _ := w.(http.Flusher)
				tick := time.NewTicker(50 * time.Millisecond)
				defer tick.Stop()
				for {
					select {
					case <-req.Context().Done():
						return
					case <-tick.C:
						mu.Lock()
						done := len(posted) > 0
						mu.Unlock()
						if done {
							raw, _ := json.Marshal(map[string]any{"type": "diff", "seq": 2,
								"changes": []map[string]any{{"kind": "need", "key": r.ID, "op": "remove"}}})
							fmt.Fprintf(w, "event: diff\ndata: %s\n\n", raw)
							if fl != nil {
								fl.Flush()
							}
							<-req.Context().Done()
							return
						}
					}
				}
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint":
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, req)
				var v map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &v)
				v["can_answer"] = true
				mu.Lock()
				if len(posted) > 0 {
					v["needs_you"] = []any{}
				}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/api/sprint/needs/"):
				b, _ := io.ReadAll(req.Body)
				var body map[string]any
				_ = json.Unmarshal(bytes.TrimSpace(b), &body)
				body["id"] = strings.TrimPrefix(req.URL.Path, "/api/sprint/needs/")
				mu.Lock()
				posted = append(posted, body)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
			default:
				next.ServeHTTP(w, req)
			}
		})
	})
	var labels string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		// The list lives in the planning panel, opened from the one box.
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll("#bd-needs button")].map(b=>b.textContent).join("|")`, &labels),
		chromedp.SendKeys(`#bd-needs input[type=text]`, "tests green", chromedp.ByQuery),
		chromedp.Click(`#bd-needs button.rec`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector("#bd-needs .bd-need")`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if labels != "Accept (recommended)|Rework|Decline all" {
		t.Errorf("buttons = %q", labels)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 1 || posted[0]["verdict"] != "allow" || posted[0]["option"] != "accept" ||
		posted[0]["reason"] != "tests green" || posted[0]["id"] != r.ID {
		t.Errorf("posted = %v", posted)
	}
	assertNoJSErrors(t, "needs answer", errs())
}

// A refresh must never replace a Needs-you row the person is typing in or has
// typed in: the reason text, focus, caret and option buttons survive any
// number of updates with changed or unchanged data, an untouched row is
// rebuilt, and a request answered elsewhere leaves without touching the rest.
// Each row also carries a chat link to its asker, absent when the asker is
// unknown.
func TestDOMSprintNeedsYouPreservesTypingAcrossRefreshes(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	needs := []any{
		map[string]any{"id": "req-aaaa1111", "short": "aaaa1111", "kind": "decision", "title": "First question",
			"state": "open", "urgency": "normal", "age_seconds": 2880, "from": "agent-one", "can_answer": true,
			"options": []any{map[string]any{"id": "ship", "name": "Ship now"}, map[string]any{"id": "hold", "name": "Hold"}}, "recommend": "ship"},
		map[string]any{"id": "req-bbbb2222", "short": "bbbb2222", "kind": "decision", "title": "Second question",
			"state": "open", "urgency": "normal", "age_seconds": 120,
			"options": []any{map[string]any{"id": "yes", "name": "Yes"}}, "recommend": "yes"},
	}
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream" {
				// The U1 typing probes below call renderNeeds directly;
				// the stream only has to deliver these rows first, then
				// hold open without diffs of its own.
				v := boardMapThrough(next, req)
				v["can_answer"] = true
				v["needs_you"] = needs
				writeStreamSnapshot(w, v)
				<-req.Context().Done()
				return
			}
			if req.Method == http.MethodGet && req.URL.Path == "/api/sprint" {
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, req)
				var v map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &v)
				v["can_answer"] = true
				v["needs_you"] = needs
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	var probe string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		// The list lives in the planning panel, opened from the one box.
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need input[type=text]`, chromedp.ByQuery),
		// Type into the first row, leave the caret mid-word, and remember the
		// exact row, input and first option button.
		chromedp.Focus(`#bd-needs .bd-need[data-need="aaaa1111"] input[type=text]`, chromedp.ByQuery),
		chromedp.SendKeys(`#bd-needs .bd-need[data-need="aaaa1111"] input[type=text]`, "my typed reason", chromedp.ByQuery),
		chromedp.Evaluate(`(() => {
			const row = document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"]');
			const input = row.querySelector('input[type=text]');
			input.setSelectionRange(3, 3);
			window.__needRow = row; window.__needInput = input;
			window.__needOption = row.querySelector('button');
			return true;
		})()`, nil),
		// Several refreshes: unchanged, then changed (new titles, ages,
		// options and recommendation), then changed again.
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [
			{id: "req-aaaa1111", short: "aaaa1111", kind: "decision", title: "First question", state: "open", urgency: "normal", age_seconds: 2880, from: "agent-one", options: [{id: "ship", name: "Ship now"}, {id: "hold", name: "Hold"}], recommend: "ship"},
			{id: "req-bbbb2222", short: "bbbb2222", kind: "decision", title: "Second question", state: "open", urgency: "normal", age_seconds: 120, options: [{id: "yes", name: "Yes"}], recommend: "yes"},
		]})`, nil),
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [
			{id: "req-aaaa1111", short: "aaaa1111", kind: "decision", title: "First question CHANGED", state: "open", urgency: "high", age_seconds: 3000, from: "agent-one", options: [{id: "ship", name: "Renamed option"}], recommend: "hold"},
			{id: "req-bbbb2222", short: "bbbb2222", kind: "decision", title: "Second question CHANGED", state: "open", urgency: "normal", age_seconds: 180, options: [{id: "yes", name: "Yes"}], recommend: "yes"},
		]})`, nil),
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [
			{id: "req-aaaa1111", short: "aaaa1111", kind: "decision", title: "First question CHANGED AGAIN", state: "open", urgency: "high", age_seconds: 3060, from: "agent-one", options: [{id: "ship", name: "Renamed again"}], recommend: "hold"},
			{id: "req-bbbb2222", short: "bbbb2222", kind: "decision", title: "Second question CHANGED", state: "open", urgency: "normal", age_seconds: 240, options: [{id: "yes", name: "Yes"}], recommend: "yes"},
		]})`, nil),
		chromedp.Evaluate(`JSON.stringify((() => {
			const row = document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"]');
			const input = row && row.querySelector('input[type=text]');
			const other = document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"]');
			const link = row && row.querySelector('.meta .conversation-link');
			const otherLink = other && other.querySelector('.meta .conversation-link');
			return {
				sameRow: row === window.__needRow,
				sameInput: input === window.__needInput,
				sameOption: !!row && row.querySelector('button') === window.__needOption,
				value: input ? input.value : "",
				focused: document.activeElement === input,
				caret: input ? input.selectionStart : -1,
				option: row ? row.querySelector('button').textContent : "",
				otherTitle: other ? other.querySelector('.t').textContent : "",
				linkHref: link ? link.href : "",
				linkLabel: link ? link.getAttribute('aria-label') : "",
				otherLink: !!otherLink,
			};
		})())`, &probe),
	); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(probe), &got); err != nil {
		t.Fatalf("probe: %v (%s)", err, probe)
	}
	if got["sameRow"] != true || got["sameInput"] != true || got["sameOption"] != true {
		t.Errorf("in-use row was replaced across refreshes: %v", got)
	}
	if got["value"] != "my typed reason" || got["focused"] != true || got["caret"] != float64(3) {
		t.Errorf("typing not preserved (value/focus/caret): %v", got)
	}
	if got["option"] != "Ship now (recommended)" {
		t.Errorf("chosen option not preserved: %v", got)
	}
	if got["otherTitle"] != "decision: Second question CHANGED" {
		t.Errorf("untouched row should be rebuilt with changed data: %v", got)
	}
	if !strings.Contains(got["linkHref"].(string), "dm=agent-one") || got["linkLabel"] != "Chat 1:1 with agent-one" {
		t.Errorf("chat link = %v, want a dm link to the asker agent-one", got)
	}
	if got["otherLink"] != false {
		t.Errorf("a row with an unknown asker must have no chat link: %v", got)
	}

	// Answered elsewhere: the second request disappears, the typed row is
	// still the same node with its text and focus.
	var after string
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [
			{id: "req-aaaa1111", short: "aaaa1111", kind: "decision", title: "First question CHANGED AGAIN", state: "open", urgency: "high", age_seconds: 3120, from: "agent-one", options: [{id: "ship", name: "Renamed again"}], recommend: "hold"},
		]})`, nil),
		chromedp.Evaluate(`JSON.stringify({
			rows: document.querySelectorAll('#bd-needs .bd-need').length,
			gone: !document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"]'),
			sameRow: document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"]') === window.__needRow,
			value: document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"] input[type=text]').value,
			focused: document.activeElement === window.__needInput,
		})`, &after),
	); err != nil {
		t.Fatal(err)
	}
	var gone map[string]any
	if err := json.Unmarshal([]byte(after), &gone); err != nil {
		t.Fatalf("after probe: %v (%s)", err, after)
	}
	if gone["rows"] != float64(1) || gone["gone"] != true || gone["sameRow"] != true ||
		gone["value"] != "my typed reason" || gone["focused"] != true {
		t.Errorf("answered row must leave without touching the typed row: %v", gone)
	}
	assertNoJSErrors(t, "needs preserve typing", errs())
}
