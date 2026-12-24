//go:build verifydom

package webconsole

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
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
	// The overview shows ONE box: open-request count, severity word, newest
	// open request title, and one action.
	low := strings.ToLower(box)
	if !strings.Contains(box, "Plan with me") ||
		!strings.Contains(box, "1 open request: Ship the check-in hotfix?") ||
		!(strings.Contains(low, "urgent") || strings.Contains(low, "waiting") || strings.Contains(low, "low")) {
		t.Errorf("needs box text = %q", box)
	}
	assertNoJSErrors(t, "needs read-only", errs())
}

// A viewer the server says can answer gets one button per option, each naming
// its key and its sentence, with the recommendation first and marked; decline
// stands apart with its effect; and a click posts that option.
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
								"changes": []map[string]any{{"kind": "need", "key": r.ID, "op": "remove"},
									{"kind": "needs", "key": "summary", "op": "upsert", "value": map[string]any{
										"count": 0, "severity": "none", "line": "Nothing is waiting on you.", "approvals": 0}}}})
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
	var labels, boxAfter string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		// The list lives in the planning panel, opened from the one box.
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll("#bd-needs button")].map(b=>b.textContent).join("|")`, &labels),
		chromedp.SendKeys(`#bd-needs input[type=text]`, "tests green", chromedp.ByQuery),
		chromedp.Click(`#bd-needs button.rec`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector("#bd-needs .bd-need")`, nil),
		chromedp.Text(`bashy-needs`, &boxAfter, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if labels != "Recommended: accept Accept|rework Rework|Decline all" {
		t.Errorf("buttons = %q", labels)
	}
	if !strings.Contains(boxAfter, "No open requests waiting on you.") || strings.Contains(boxAfter, "Review the lifted specs") {
		t.Errorf("needs box after answer = %q, want none-open message without answered title", boxAfter)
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
	if got["option"] != "Recommended: ship Ship now" {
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

// The one Needs-you box and its planning panel sit at the very top of the
// sprint board body (above bashy-stats gauges), state the open-request count
// and newest request title ahead of any mixed agenda line, say when none are
// open, and update live when requests arrive or leave.
func TestDOMSprintNeedsBoxTopPositionCountLatestAndLiveUpdates(t *testing.T) {
	stubFilterBoard(t)
	isolatePlanning(t)

	initialNeedsYou := []any{
		map[string]any{"id": "req-1111aaaa", "short": "1111aaaa", "kind": "decision",
			"title": "Oldest question on Sprint 401", "state": "open", "urgency": "normal",
			"created": "2026-12-19T08:00:00Z", "age_seconds": 3600},
		map[string]any{"id": "req-2222bbbb", "short": "2222bbbb", "kind": "decision",
			"title": "Middle question on Sprint 812", "state": "open", "urgency": "normal",
			"created": "2026-12-19T08:30:00Z", "age_seconds": 1800},
		map[string]any{"id": "req-3333cccc", "short": "3333cccc", "kind": "approval",
			"title": "Approve Sprint 937 release", "state": "open", "urgency": "normal",
			"created": "2026-12-19T09:00:00Z", "age_seconds": 120},
	}
	mixedSummary := map[string]any{
		"count":    137,
		"severity": "red",
		"line":     "Sprint #385 is overdue: stabilize hub and 136 more",
		"by_severity": map[string]any{
			"red": 120, "amber": 15, "grey": 2,
		},
		// The box draws the record's approvals and newest_approval (Sprint 938).
		"approvals":       3,
		"newest_approval": map[string]any{"id": "req-3333cccc", "title": "Approve Sprint 937 release"},
	}

	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream" {
				v := boardMapThrough(next, req)
				v["needs_you"] = initialNeedsYou
				v["needs"] = mixedSummary
				writeStreamSnapshot(w, v)
				<-req.Context().Done()
				return
			}
			if req.Method == http.MethodGet && req.URL.Path == "/api/sprint" {
				v := boardMapThrough(next, req)
				v["needs_you"] = initialNeedsYou
				v["needs"] = mixedSummary
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
				return
			}
			next.ServeHTTP(w, req)
		})
	})

	type boxProbe struct {
		Children  []string `json:"children"`
		BoxAbove  bool     `json:"boxAbove"`
		PlanAbove bool     `json:"planAbove"`
		Count     string   `json:"count"`
		Severity  string   `json:"severity"`
		SevWord   string   `json:"sevWord"`
		Line      string   `json:"line"`
	}
	readBox := `JSON.stringify((() => {
		const main = document.getElementById("bd-page");
		const box = document.getElementById("bd-needs-box");
		const plan = document.getElementById("bd-plan");
		const stats = main.querySelector("bashy-stats");
		const br = box.getBoundingClientRect();
		const pr = plan.getBoundingClientRect();
		const sr = stats.getBoundingClientRect();
		return {
			children: [...main.children].slice(0, 3).map(n => n.id || n.tagName.toLowerCase()),
			boxAbove: br.height > 0 && sr.height > 0 && br.bottom <= sr.top + 1,
			planAbove: !plan.hidden && pr.height > 0 && br.bottom <= pr.top + 1 && pr.bottom <= sr.top + 1,
			count: box.querySelector(".count")?.textContent || "",
			severity: box.dataset.severity || "",
			sevWord: (box.querySelector(".sev")?.textContent || "").toLowerCase(),
			line: box.querySelector(".line")?.textContent || "",
		};
	})())`

	var rawInitial, rawOpenPlan, rawArrived, rawNoneWithAgenda, rawAllClear string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.WaitVisible(`bashy-needs[data-severity]`, chromedp.ByQuery),
		chromedp.WaitVisible(`bashy-stats svg[data-gauge], bashy-stats .instruments`, chromedp.ByQuery),
		chromedp.Evaluate(readBox, &rawInitial),
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-plan`, chromedp.ByQuery),
		chromedp.Evaluate(readBox, &rawOpenPlan),
		// Live arrival of a 4th, newer approval over the board stream.
		chromedp.Evaluate(`applyDiff([{kind: "need", key: "req-0000dddd", op: "upsert", value: {
			id: "req-0000dddd", short: "0000dddd", kind: "approval",
			title: "Approve hotfix 938 deploy", state: "open", urgency: "normal",
			created: "2026-12-19T09:15:00Z", age_seconds: 5
		}}, {kind: "needs", key: "summary", op: "upsert", value: {
			count: 138, severity: "red", line: "Sprint #385 is overdue: stabilize hub and 137 more",
			approvals: 4, newest_approval: {id: "req-0000dddd", title: "Approve hotfix 938 deploy"}
		}}])`, nil),
		chromedp.Evaluate(readBox, &rawArrived),
		// All open requests answered while overdue sprints remain in the agenda.
		chromedp.Evaluate(`applyDiff([
			{kind: "need", key: "req-1111aaaa", op: "remove"},
			{kind: "need", key: "req-2222bbbb", op: "remove"},
			{kind: "need", key: "req-3333cccc", op: "remove"},
			{kind: "need", key: "req-0000dddd", op: "remove"},
			{kind: "needs", key: "summary", op: "upsert", value: {
				count: 134, severity: "red", line: "Sprint #385 is overdue: stabilize hub and 133 more", approvals: 0
			}}
		])`, nil),
		chromedp.Evaluate(readBox, &rawNoneWithAgenda),
		// Agenda also clears completely.
		chromedp.Evaluate(`applyDiff([{kind: "needs", key: "summary", op: "upsert", value: {
			count: 0, severity: "none", line: "Nothing is waiting on you."
		}}])`, nil),
		chromedp.Evaluate(readBox, &rawAllClear),
	); err != nil {
		t.Fatal(err)
	}

	decode := func(name, raw string) boxProbe {
		t.Helper()
		var p boxProbe
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatalf("%s: %v (%s)", name, err, raw)
		}
		return p
	}

	initP := decode("initial", rawInitial)
	if strings.Join(initP.Children, ",") != "bd-needs-box,bd-plan,bashy-stats" {
		t.Errorf("top of #bd-page = %v, want [bd-needs-box bd-plan bashy-stats]", initP.Children)
	}
	if !initP.BoxAbove {
		t.Errorf("needs box is not rendered above bashy-stats gauges: %+v", initP)
	}
	if initP.Count != "3" || initP.Severity != "red" || initP.SevWord != "urgent" {
		t.Errorf("initial box = %+v, want count=3 severity=red/urgent", initP)
	}
	reqIdx := strings.Index(initP.Line, "3 open requests · latest: Approve Sprint 937 release")
	mixIdx := strings.Index(initP.Line, "Sprint #385 is overdue")
	if reqIdx < 0 || mixIdx < 0 || reqIdx >= mixIdx {
		t.Errorf("initial line = %q, want open-request count and newest title ahead of mixed agenda line", initP.Line)
	}
	if strings.Contains(initP.Line, "Oldest question") {
		t.Errorf("initial line showed oldest instead of newest request: %q", initP.Line)
	}

	openP := decode("openPlan", rawOpenPlan)
	if !openP.PlanAbove {
		t.Errorf("opened planning panel must sit directly below needs box and above bashy-stats: %+v", openP)
	}

	arrP := decode("arrived", rawArrived)
	if arrP.Count != "4" || !strings.Contains(arrP.Line, "4 open requests · latest: Approve hotfix 938 deploy") {
		t.Errorf("after arrival = %+v, want count=4 and newest title Approve hotfix 938 deploy", arrP)
	}

	noneAgendaP := decode("noneWithAgenda", rawNoneWithAgenda)
	if noneAgendaP.Count != "0" || noneAgendaP.Severity != "red" ||
		!strings.HasPrefix(noneAgendaP.Line, "No open requests waiting on you.") ||
		!strings.Contains(noneAgendaP.Line, "Sprint #385 is overdue") {
		t.Errorf("after answering all requests with overdue sprints remaining = %+v", noneAgendaP)
	}

	clearP := decode("allClear", rawAllClear)
	if clearP.Count != "0" || clearP.Severity != "none" || clearP.SevWord != "clear" ||
		clearP.Line != "No open requests waiting on you." {
		t.Errorf("when nothing is open = %+v, want count=0 severity=none/clear and none-open message", clearP)
	}

	assertNoJSErrors(t, "needs box top position and live updates", errs())
}

// needsServer serves the board with these request rows, answerable, on the
// poll and on the stream, so the page shows them as the server would and a
// refresh brings the same rows back.
func needsServer(needs *[]any) func(http.Handler) http.Handler {
	with := func(v map[string]any) map[string]any {
		v["can_answer"] = true
		v["needs_you"] = *needs
		return v
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream":
				writeStreamSnapshot(w, with(boardMapThrough(next, req)))
				<-req.Context().Done()
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(with(boardMapThrough(next, req)))
			default:
				next.ServeHTTP(w, req)
			}
		})
	}
}

// The owner's own request: each option names the key an agent's advice and
// the CLI use, then its sentence; the default comes first and is marked at the
// start, not at the end of the sentence; decline stands apart on its own line
// and says what it does; a request asked this instant does not read "just now
// ago"; and the card carries what `bashy approve show` names — the precedent
// behind the recommendation, what the request belongs to and what it
// declares. At phone width every option has the page's width for its sentence.
func TestDOMSprintNeedsYouCardNamesOptions(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	needs := []any{map[string]any{"id": "6c24a69d", "short": "6c24a69d", "kind": "decision", "title": "Drive Duet through your browser?",
		"state": "open", "urgency": "normal", "age_seconds": 0, "from": "agent-one", "recommend": "sheet", "default": "sheet",
		"precedent": "story-4762", "refs": []any{"todo:0f9bac25"}, "fields": []any{map[string]any{"name": "cost", "value": 5, "unit": "usd"}},
		"answer": "bashy approve allow 6c24a69d --option sheet",
		"options": []any{
			map[string]any{"id": "drive", "name": "Drive Duet through my browser anyway, I accept the terms question"},
			map[string]any{"id": "sheet", "name": "I type them myself from the prompt list (browser or phone)"}}}}
	base, ctx, errs := domEnvWrapped(t, Options{}, needsServer(&needs))
	const read = `JSON.stringify((() => {
		const row = document.querySelector('#bd-needs .bd-need');
		const buttons = [...row.querySelectorAll('button')];
		const opts = buttons.slice(0, -1), decline = buttons[buttons.length - 1];
		const under = (b, a) => !!b && !!a && b.getBoundingClientRect().top >= a.getBoundingClientRect().bottom - 1;
		return {
			labels: buttons.map(b => b.textContent),
			keys: opts.map(b => b.querySelector('.key')?.textContent || ""),
			rec: opts.map(b => b.classList.contains('rec')),
			sentenceBelowKey: opts.map(b => under(b.querySelector('.name'), b.querySelector('.key'))),
			stacked: under(opts[1], opts[0]),
			apart: decline.parentElement.classList.contains('decline') && under(decline.parentElement, opts[1]),
			effect: decline.parentElement.textContent,
			meta: row.querySelector('.meta').textContent,
			lines: [...row.querySelectorAll(':scope > .meta')].map(m => m.textContent),
			fits: opts.every(b => b.scrollWidth <= b.clientWidth + 1),
			width: window.innerWidth,
		};
	})())`
	probe := func(width, height int64, mobile bool) map[string]any {
		t.Helper()
		var raw string
		if err := chromedp.Run(ctx,
			emulation.SetDeviceMetricsOverride(width, height, 1, mobile),
			chromedp.Sleep(250*time.Millisecond),
			chromedp.Evaluate(read, &raw),
		); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("probe: %v (%s)", err, raw)
		}
		return got
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	for _, size := range []struct {
		width, height int64
		mobile        bool
	}{{1280, 900, false}, {390, 844, true}} {
		got := probe(size.width, size.height, size.mobile)
		if labels := got["labels"].([]any); len(labels) != 3 ||
			labels[0] != "Default: sheet I type them myself from the prompt list (browser or phone)" ||
			labels[1] != "drive Drive Duet through my browser anyway, I accept the terms question" ||
			labels[2] != "Decline all" {
			t.Errorf("%dpx: buttons = %v", size.width, labels)
		}
		if !reflect.DeepEqual(got["keys"], []any{"sheet", "drive"}) || !reflect.DeepEqual(got["rec"], []any{true, false}) {
			t.Errorf("%dpx: keys = %v marked = %v, want sheet first and marked, then drive", size.width, got["keys"], got["rec"])
		}
		if below, ok := got["sentenceBelowKey"].([]any); !ok || below[0] != true || below[1] != true {
			t.Errorf("%dpx: a sentence shares the key's line: %v", size.width, got["sentenceBelowKey"])
		}
		if got["apart"] != true {
			t.Errorf("%dpx: decline is not apart on its own line", size.width)
		}
		if effect := got["effect"].(string); !strings.Contains(effect, "Decline all") || !strings.Contains(effect, "none of the options is chosen") {
			t.Errorf("%dpx: decline does not say what it does: %q", size.width, effect)
		}
		if meta := got["meta"].(string); !strings.Contains(meta, "asked just now") || strings.Contains(meta, "just now ago") ||
			!strings.Contains(meta, "recommended by story-4762") {
			t.Errorf("%dpx: the line of facts reads %q", size.width, meta)
		}
		if lines := strings.Join(toStrings(got["lines"]), "|"); !strings.Contains(lines, "belongs to: todo:0f9bac25") ||
			!strings.Contains(lines, "declares: cost 5 usd") {
			t.Errorf("%dpx: the card lacks what approve show names: %q", size.width, lines)
		}
		if got["fits"] != true {
			t.Errorf("%dpx: an option does not fit the page width", size.width)
		}
	}
	assertNoJSErrors(t, "needs card names options", errs())
}

// A recommendation may follow a recorded answer and so name another option
// than the requester's default. Both are then marked for what they are: the
// default first, the recommendation after it, each with its own word.
func TestDOMSprintNeedsYouDefaultAndRecommendationDiffer(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	needs := []any{map[string]any{
		"id": "6c24a69d", "short": "6c24a69d", "kind": "decision", "title": "Drive Duet through your browser?",
		"recommend": "sheet", "default": "drive", "state": "open", "urgency": "normal",
		"options": []any{
			map[string]any{"id": "drive", "name": "Drive Duet anyway"},
			map[string]any{"id": "sheet", "name": "I type them myself"},
			map[string]any{"id": "later", "name": "Ask me tomorrow"},
		}}}
	base, ctx, errs := domEnvWrapped(t, Options{}, needsServer(&needs))
	var labels, marks string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
		chromedp.Evaluate(`JSON.stringify([...document.querySelectorAll('#bd-needs .bd-need button')].map(b => b.textContent + (b.classList.contains('rec') ? ' [marked]' : '')))`, &labels),
		chromedp.Evaluate(`JSON.stringify([...document.querySelectorAll('#bd-needs .bd-need button .mark')].map(m => m.textContent))`, &marks),
	); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(toStrings(jsonList(t, labels)), "|"); got != "Default: drive Drive Duet anyway [marked]|Recommended: sheet I type them myself [marked]|later Ask me tomorrow|Decline all" {
		t.Errorf("buttons = %q", got)
	}
	if got := strings.Join(toStrings(jsonList(t, marks)), "|"); got != "Default:|Recommended:" {
		t.Errorf("marks = %q", got)
	}
	assertNoJSErrors(t, "default and recommendation differ", errs())
}

// toStrings joins a probed list of strings.
func toStrings(v any) []string {
	parts, _ := v.([]any)
	out := make([]string, len(parts))
	for i, p := range parts {
		out[i], _ = p.(string)
	}
	return out
}

// jsonList is a JSON array of strings as the page returned it.
func jsonList(t *testing.T, raw string) []any {
	t.Helper()
	var v []any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("probe: %v (%s)", err, raw)
	}
	return v
}

// A refresh never changes a row under the reader: one with the keyboard
// focus in it, or the pointer on it, is kept as it is, and is rebuilt once
// neither is. A row with neither is rebuilt, as before.
func TestDOMSprintNeedsYouKeepsRowUnderReader(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	row := func(id, title string) map[string]any {
		return map[string]any{"id": "req-" + id, "short": id, "kind": "decision", "title": title, "state": "open", "urgency": "normal", "age_seconds": 120,
			"options": []any{map[string]any{"id": "yes", "name": "Yes"}}, "recommend": "yes"}
	}
	needs := []any{row("aaaa1111", "First question"), row("bbbb2222", "Second question")}
	base, ctx, errs := domEnvWrapped(t, Options{}, needsServer(&needs))
	const remember = `(() => {
		window.__a = document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"]');
		window.__b = document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"]');
		return true; })()`
	const probe = `JSON.stringify({
		sameA: document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"]') === window.__a,
		sameB: document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"]') === window.__b,
		titleA: window.__a.isConnected ? window.__a.querySelector('.t').textContent : document.querySelector('#bd-needs .bd-need[data-need="aaaa1111"] .t').textContent,
		titleB: document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"] .t').textContent,
		focused: document.activeElement === window.__a.querySelector('button'),
	})`
	refresh := func(a, b string) map[string]any {
		t.Helper()
		first, second := row("aaaa1111", a), row("bbbb2222", b)
		needs[0], needs[1] = first, second
		var raw string
		if err := chromedp.Run(ctx,
			chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [`+jsObject(first)+`, `+jsObject(second)+`]})`, nil),
			chromedp.Evaluate(probe, &raw),
		); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("probe: %v (%s)", err, raw)
		}
		return got
	}
	// A viewport tall enough for both rows: the pointer can only rest on a
	// row it can reach.
	if err := chromedp.Run(ctx,
		emulation.SetDeviceMetricsOverride(1280, 900, 1, false),
		chromedp.Navigate(base+"/sprint/"),
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
		// The keyboard reaches the first option of the first row: no typing.
		chromedp.Focus(`#bd-needs .bd-need[data-need="aaaa1111"] button`, chromedp.ByQuery),
		chromedp.Evaluate(remember, nil),
	); err != nil {
		t.Fatal(err)
	}
	if got := refresh("First question CHANGED", "Second question CHANGED"); got["sameA"] != true || got["focused"] != true ||
		got["titleA"] != "decision: First question" || got["sameB"] != false || got["titleB"] != "decision: Second question CHANGED" {
		t.Errorf("focused row changed, or untouched row kept: %v", got)
	}
	// The pointer comes to rest on the second row: it is now under the reader.
	var at struct{ X, Y float64 }
	if err := chromedp.Run(ctx, chromedp.Evaluate(remember, nil),
		chromedp.Evaluate(`(() => {
			const r = document.querySelector('#bd-needs .bd-need[data-need="bbbb2222"]').getBoundingClientRect();
			return {X: r.left + r.width / 2, Y: r.top + r.height / 2}; })()`, &at),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.MouseEvent(input.MouseMoved, at.X, at.Y)); err != nil {
		t.Fatal(err)
	}
	if got := refresh("First question CHANGED AGAIN", "Second question CHANGED AGAIN"); got["sameB"] != true || got["titleB"] != "decision: Second question CHANGED" {
		t.Errorf("row under the pointer changed: %v", got)
	}
	// The pointer leaves: the next refresh brings the row up to date.
	if err := chromedp.Run(ctx, chromedp.MouseEvent(input.MouseMoved, 2, 2)); err != nil {
		t.Fatal(err)
	}
	if got := refresh("First question CHANGED ONCE MORE", "Second question CHANGED ONCE MORE"); got["sameB"] != false || got["titleB"] != "decision: Second question CHANGED ONCE MORE" {
		t.Errorf("row was kept after the pointer left: %v", got)
	}
	assertNoJSErrors(t, "needs row under reader", errs())
}

// jsObject is one request row as the page's JavaScript literal.
func jsObject(m map[string]any) string {
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// A report that needs no decision is never drawn as one: the reports stand
// apart from the requests that wait on a choice, folded, with their count and
// one "Clear all reports" button that says what it does. One click posts one
// clear; the reports leave and the approval stays with its buttons, each
// saying which answer it is. While the fold is open under the reader a refresh
// changes nothing in it but its count. A viewer who cannot answer sees the
// reports and no button.
func TestDOMSprintNeedsYouReportsStandApart(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	approval := map[string]any{"id": "approval-1", "short": "approval-1", "kind": "approval", "title": "Deploy the hotfix",
		"state": "open", "urgency": "normal", "age_seconds": 60, "from": "agent-one", "answer": "bashy approve allow approval-1"}
	report := func(i int, title string) map[string]any {
		return map[string]any{"id": fmt.Sprintf("fb-%08d", i), "short": fmt.Sprintf("fb-%d", i), "kind": "triage", "title": title,
			"state": "open", "urgency": "low", "age_seconds": 120, "from": "intake", "report": true, "refs": []any{fmt.Sprintf("todo:fb-%d", i)}}
	}
	var needs []any
	mu := sync.Mutex{}
	cleared := 0
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream":
				// The stream carries the board the poll case serves, and
				// brings one diff after the clear, as the server's stream would.
				v := boardMapThrough(next, req)
				v["can_answer"] = true
				mu.Lock()
				v["needs_you"] = needs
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
						done := cleared > 0
						mu.Unlock()
						if !done {
							continue
						}
						changes := []map[string]any{}
						for i := 1; i <= 5; i++ {
							changes = append(changes, map[string]any{"kind": "need", "key": fmt.Sprintf("fb-%08d", i), "op": "remove"})
						}
						changes = append(changes, map[string]any{"kind": "needs", "key": "summary", "op": "upsert", "value": map[string]any{
							"count": 1, "severity": "grey", "line": "Deploy the hotfix", "approvals": 1}})
						raw, _ := json.Marshal(map[string]any{"type": "diff", "seq": 2, "changes": changes})
						fmt.Fprintf(w, "event: diff\ndata: %s\n\n", raw)
						if fl != nil {
							fl.Flush()
						}
						<-req.Context().Done()
						return
					}
				}
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint":
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, req)
				var v map[string]any
				_ = json.Unmarshal(rec.Body.Bytes(), &v)
				v["can_answer"] = true
				mu.Lock()
				v["needs_you"] = needs
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			case req.Method == http.MethodPost && req.URL.Path == "/api/sprint/needs/reports/clear":
				mu.Lock()
				cleared++
				needs = []any{approval}
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"cleared":5}`))
			default:
				next.ServeHTTP(w, req)
			}
		})
	})
	mu.Lock()
	needs = []any{approval, report(1, "Report one"), report(2, "Report two"), report(3, "Report three"),
		report(4, "Report four"), report(5, "Report five")}
	mu.Unlock()

	const read = `JSON.stringify((() => {
		const host = document.getElementById('bd-needs');
		const group = host.querySelector('.bd-reports');
		const asks = [...host.querySelectorAll(':scope > .bd-need')];
		return {
			heading: host.querySelector('h2').textContent,
			asks: asks.map(r => r.querySelector('.t').textContent),
			askLines: asks.flatMap(r => [...r.querySelectorAll('.acts > *')].map(x => x.className + '=' + [...x.childNodes].map(c => c.textContent.trim()).filter(Boolean).join(' '))),
			group: !!group,
			same: group === window.__g,
			open: group ? group.open : null,
			summary: group ? group.querySelector('summary').textContent : '',
			reports: group ? [...group.querySelectorAll('.bd-need.report')].map(r => r.querySelector('.t').textContent) : [],
			reportControls: group ? group.querySelectorAll('.bd-need button, .bd-need input').length : -1,
			reportLines: group ? [...group.querySelectorAll('.bd-need.report')].map(r => [...r.querySelectorAll(':scope > .meta')].map(m => m.textContent.trim()).join(' / ')) : [],
			buttons: group ? [...group.querySelectorAll(':scope > .acts button')].map(b => b.textContent) : [],
			effect: group && group.querySelector(':scope > .acts .decline') ? group.querySelector(':scope > .acts .decline').textContent : '',
			// The count is read where it belongs: inside the folded line, not
			// carried off by some other rule on its class.
			countInLine: (() => {
				const s = group ? group.querySelector('summary') : null, c = group ? group.querySelector('summary .reports-count') : null;
				if (!s || !c) return false;
				const a = s.getBoundingClientRect(), b = c.getBoundingClientRect();
				return b.width > 30 && b.height > 8 && b.left >= a.left - 1 && b.right <= a.right + 1 && b.top >= a.top - 1 && b.bottom <= a.bottom + 1;
			})(),
		};
	})())`
	probe := func(step string) map[string]any {
		t.Helper()
		var raw string
		if err := chromedp.Run(ctx, chromedp.Evaluate(read, &raw)); err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("%s: probe: %v (%s)", step, err, raw)
		}
		return got
	}
	join := func(v any) string {
		parts, _ := v.([]any)
		out := make([]string, len(parts))
		for i, p := range parts {
			out[i], _ = p.(string)
		}
		return strings.Join(out, "|")
	}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		chromedp.Click(`bashy-needs button.plan`, chromedp.ByQuery),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	got := probe("folded")
	if got["heading"] != "Needs you (6)" || join(got["asks"]) != "approval: Deploy the hotfix" {
		t.Errorf("heading/asks: %v %v", got["heading"], got["asks"])
	}
	if lines := join(got["askLines"]); !strings.Contains(lines, "plain=Allow answers yes") || !strings.Contains(lines, "decline=Deny answers no") {
		t.Errorf("the approval's answers do not say which they are: %q", lines)
	}
	if got["group"] != true || got["open"] != false || !strings.HasPrefix(got["summary"].(string), "Reports (5)") || got["countInLine"] != true {
		t.Errorf("reports are not folded apart with their count: group=%v open=%v summary=%q count in the line=%v",
			got["group"], got["open"], got["summary"], got["countInLine"])
	}
	if reports := join(got["reports"]); reports != "triage: Report one|triage: Report two|triage: Report three|triage: Report four|triage: Report five" {
		t.Errorf("reports = %q", reports)
	}
	if got["reportControls"] != float64(0) {
		t.Errorf("a report carries an answer control: %v", got["reportControls"])
	}
	if lines := join(got["reportLines"]); !strings.Contains(lines, "belongs to: todo:fb-1") || !strings.Contains(lines, "from intake") {
		t.Errorf("a report does not say what it belongs to or who asks: %q", lines)
	}
	if buttons := join(got["buttons"]); buttons != "Clear all reports" {
		t.Errorf("clear buttons = %q", buttons)
	}
	if !strings.Contains(got["effect"].(string), "answers no approval or decision") {
		t.Errorf("the clear does not say what it does: %q", got["effect"])
	}

	// The reader opens the fold; a refresh changes nothing in it but its count.
	six := report(6, "Report six")
	first := report(1, "Report one CHANGED")
	if err := chromedp.Run(ctx,
		chromedp.Click(`#bd-needs .bd-reports summary`, chromedp.ByQuery),
		chromedp.Evaluate(`window.__g = document.querySelector('#bd-needs .bd-reports'); true`, nil),
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [`+jsObject(approval)+`, `+jsObject(first)+`, `+jsObject(report(2, "Report two"))+`, `+
			jsObject(report(3, "Report three"))+`, `+jsObject(report(4, "Report four"))+`, `+jsObject(report(5, "Report five"))+`, `+jsObject(six)+`]})`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if got := probe("open under the reader"); got["same"] != true || got["open"] != true || len(got["reports"].([]any)) != 5 ||
		!strings.HasPrefix(got["summary"].(string), "Reports (6)") || got["countInLine"] != true || strings.Contains(join(got["reports"]), "CHANGED") {
		t.Errorf("an open fold changed under the reader: %v", got)
	}

	if err := chromedp.Run(ctx,
		chromedp.Click(`#bd-needs .bd-reports .acts button`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('#bd-needs .bd-reports') && document.querySelectorAll('#bd-needs > .bd-need').length === 1`, nil),
	); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	posts := cleared
	mu.Unlock()
	if posts != 1 {
		t.Errorf("the clear posted %d times, want once", posts)
	}
	if got := probe("after the clear"); got["group"] != false || join(got["asks"]) != "approval: Deploy the hotfix" ||
		!strings.Contains(join(got["askLines"]), "Allow") || !strings.Contains(join(got["askLines"]), "Deny") {
		t.Errorf("after the clear: %v", got)
	}

	// Someone who cannot answer sees the reports, and no button.
	if err := chromedp.Run(ctx, chromedp.Evaluate(`renderNeeds({can_answer: false, needs_you: [`+jsObject(approval)+`, `+jsObject(report(1, "Report one"))+`]})`, nil)); err != nil {
		t.Fatal(err)
	}
	if got := probe("read-only"); got["group"] != true || join(got["buttons"]) != "" || got["reportControls"] != float64(0) ||
		!strings.Contains(join(got["askLines"]), "Sign in as the host owner") {
		t.Errorf("read-only: %v", got)
	}
	assertNoJSErrors(t, "reports stand apart", errs())
}
