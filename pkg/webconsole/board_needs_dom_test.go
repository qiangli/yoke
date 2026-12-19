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
	if labels != "Accept (recommended)|Rework|Decline all" {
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
