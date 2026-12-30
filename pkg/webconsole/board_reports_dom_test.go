//go:build verifydom

package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// reportsBoard serves the board with these request rows, answerable when
// answer is set, and brings one diff after the clear, as the server's stream would.
func reportsBoard(needs *[]any, answer *bool, cleared *int) func(http.Handler) http.Handler {
	// The lock is held only around each read: the stream request outlives them all.
	var mu sync.Mutex
	var removed []string
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			switch {
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/stream":
				v := boardMapThrough(next, req)
				mu.Lock()
				if *answer {
					v["can_answer"] = true
				}
				v["needs_you"] = *needs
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
						done, gone := *cleared > 0, append([]string(nil), removed...)
						mu.Unlock()
						if !done {
							continue
						}
						// What the server's stream would say: each cleared
						// report leaves, and the summary follows.
						changes := []map[string]any{}
						for _, id := range gone {
							changes = append(changes, map[string]any{"kind": "need", "key": id, "op": "remove"})
						}
						changes = append(changes, map[string]any{"kind": "needs", "key": "summary", "op": "upsert", "value": map[string]any{
							"count": 2, "severity": "amber", "line": "Deploy the hotfix and 1 more", "approvals": 2}})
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
				mu.Lock()
				if *answer {
					v["can_answer"] = true
				}
				v["needs_you"] = *needs
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(v)
			case req.Method == http.MethodPost && req.URL.Path == "/api/sprint/needs/reports/clear":
				mu.Lock()
				*cleared++
				kept := []any{}
				for _, n := range *needs {
					if m, _ := n.(map[string]any); m != nil && m["report"] == true {
						removed = append(removed, m["id"].(string))
						continue
					}
					kept = append(kept, n)
				}
				*needs = kept
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"cleared":5}`))
			default:
				next.ServeHTTP(w, req)
			}
		})
	}
}

func reportRow(i int, title string) map[string]any {
	return map[string]any{"id": fmt.Sprintf("fb-%08d", i), "short": fmt.Sprintf("fb-%d", i), "kind": "triage", "title": title,
		"state": "open", "urgency": "low", "age_seconds": 120, "from": "intake", "report": true, "refs": []any{fmt.Sprintf("todo:fb-%d", i)}}
}

var needsApproval = map[string]any{"id": "approval-1", "short": "approval-1", "kind": "approval", "title": "Deploy the hotfix",
	"state": "open", "urgency": "normal", "age_seconds": 60, "from": "agent-one", "answer": "bashy approve allow approval-1"}

// needsQuestion is an info request an agent raised to ask the person
// something: a question, not a report.
var needsQuestion = map[string]any{"id": "question-1", "short": "question-1", "kind": "info", "title": "Which database shall I use for the import?",
	"state": "open", "urgency": "normal", "age_seconds": 30, "from": "agent-one", "answer": "bashy approve allow question-1"}

// A report that needs no decision is never drawn as one: the reports stand
// apart from the requests that wait on a choice, folded, with their count, and
// one "Clear all reports" button that says what it does and is there while the
// reports are folded. The title counts the requests only. An info request an
// agent raises to ask something is a question, not a report: it stays a
// request, unfolded, with its reason box. One click posts one clear; the
// reports leave and both requests stay with their buttons. While the fold is
// open under the reader a refresh changes nothing in it but its count. A
// viewer who cannot answer sees the reports and no button.
func TestDOMSprintNeedsYouReportsStandApart(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	answer, cleared := true, 0
	var needs []any
	reset := func() {
		needs = []any{needsApproval, needsQuestion, reportRow(1, "Report one"), reportRow(2, "Report two"),
			reportRow(3, "Report three"), reportRow(4, "Report four"), reportRow(5, "Report five")}
	}
	reset()
	base, ctx, errs := domEnvWrapped(t, Options{}, reportsBoard(&needs, &answer, &cleared))
	const read = `JSON.stringify((() => {
		const host = document.getElementById('bd-needs');
		const group = host.querySelector('.bd-reports');
		const fold = group ? group.querySelector('details') : null;
		const asks = [...host.querySelectorAll(':scope > .bd-need')];
		const shown = (e) => { if (!e) return false; const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
		const s = fold ? fold.querySelector('summary') : null, c = fold ? fold.querySelector('summary .reports-count') : null;
		const a = s ? s.getBoundingClientRect() : null, b = c ? c.getBoundingClientRect() : null;
		const clear = group ? group.querySelector(':scope > .acts button') : null;
		return {
			signIns: host.querySelectorAll(".need-host a").length,
			heading: host.querySelector('h2').textContent,
			asks: asks.map(r => r.querySelector('.t').textContent),
			askLines: asks.map(r => [...r.querySelectorAll('.acts > *')].map(x => x.className + '=' +
				[...x.childNodes].map(y => y.textContent.trim()).filter(Boolean).join(' ')).join('|')),
			askInputs: asks.map(r => r.querySelectorAll('input[type=text]').length),
			reasonFirst: asks.map(r => {
				const i = r.querySelector('input[type=text]'), b = r.querySelector('.acts button');
				return !!i && !!b && !!(i.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING);
			}),
			group: !!group,
			same: group === window.__g,
			open: fold ? fold.open : null,
			summary: fold ? fold.querySelector('summary').textContent : '',
			countInLine: !!s && !!c && !!a && !!b && b.width > 30 && b.height > 8 && b.left >= a.left - 1 && b.right <= a.right + 1 &&
				b.top >= a.top - 1 && b.bottom <= a.bottom + 1,
			reports: fold ? [...fold.querySelectorAll('.bd-need.report')].map(r => r.querySelector('.t').textContent) : [],
			reportControls: group ? group.querySelectorAll('.bd-need button, .bd-need input').length : -1,
			buttons: group ? [...group.querySelectorAll(':scope > .acts button')].map(b => b.textContent) : [],
			clearWhileFolded: !!clear && !fold.contains(clear) && !fold.open && shown(clear),
			effect: group && group.querySelector(':scope > .acts .decline') ? group.querySelector(':scope > .acts .decline').textContent : '',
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
	join := func(v any) string { return strings.Join(toStrings(v), "|") }
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		clickStill(`bashy-needs button.plan`),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	got := probe("folded")
	if got["heading"] != "Needs you (2)" {
		t.Errorf("the title counts reports: %q", got["heading"])
	}
	if join(got["asks"]) != "approval: Deploy the hotfix|info: Which database shall I use for the import?" {
		t.Errorf("requests = %q; the info question must stay a request", join(got["asks"]))
	}
	// Each request: what the agent gave, the reason box that goes with every
	// answer, then the answers, each saying what it is a yes or a no to.
	const lines = "meta what=The agent gave no details Ask agent-one for details|reason=Reason (optional), sent with any answer|" +
		"plain=Allow yes to: Deploy the hotfix|decline=Deny no to: Deploy the hotfix|" +
		"meta what=The agent gave no details Ask agent-one for details|reason=Reason (optional), sent with any answer|" +
		"plain=Acknowledge the agent is told you have read this|decline=Deny no to: Which database shall I use for the import?"
	if join(got["askLines"]) != lines {
		t.Errorf("what the requests say: %q", join(got["askLines"]))
	}
	if fmt.Sprint(got["askInputs"]) != "[1 1]" || fmt.Sprint(got["reasonFirst"]) != "[true true]" {
		t.Errorf("each request keeps its reason box, ahead of its answers: inputs %v reason first %v", got["askInputs"], got["reasonFirst"])
	}
	if got["group"] != true || got["open"] != false || !strings.HasPrefix(got["summary"].(string), "Reports (5)") || got["countInLine"] != true {
		t.Errorf("reports are not folded apart with their count: %v %v %q %v", got["group"], got["open"], got["summary"], got["countInLine"])
	}
	if reports := join(got["reports"]); reports != "triage: Report one|triage: Report two|triage: Report three|triage: Report four|triage: Report five" {
		t.Errorf("reports = %q", reports)
	}
	if got["reportControls"] != float64(0) {
		t.Errorf("a report carries an answer control: %v", got["reportControls"])
	}
	if buttons := join(got["buttons"]); buttons != "Clear all reports" || got["clearWhileFolded"] != true {
		t.Errorf("clear buttons = %q, there while folded = %v", buttons, got["clearWhileFolded"])
	}
	if got["effect"] != "Clear all reports marks 5 reports as seen; answers no approval or decision" {
		t.Errorf("the clear line does not read as one sentence: %q", got["effect"])
	}

	// The reader opens the fold; a refresh changes nothing in it but its count.
	if err := chromedp.Run(ctx,
		chromedp.Click(`#bd-needs .bd-reports summary`, chromedp.ByQuery),
		chromedp.Evaluate(`window.__g = document.querySelector('#bd-needs .bd-reports'); true`, nil),
		chromedp.Evaluate(`renderNeeds({can_answer: true, needs_you: [`+jsObject(needsApproval)+`, `+jsObject(needsQuestion)+`, `+
			jsObject(reportRow(1, "Report one CHANGED"))+`, `+jsObject(reportRow(2, "Report two"))+`, `+jsObject(reportRow(3, "Report three"))+`, `+
			jsObject(reportRow(4, "Report four"))+`, `+jsObject(reportRow(5, "Report five"))+`, `+jsObject(reportRow(6, "Report six"))+`]})`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if got := probe("open under the reader"); got["same"] != true || got["open"] != true || len(got["reports"].([]any)) != 5 ||
		!strings.HasPrefix(got["summary"].(string), "Reports (6)") || got["countInLine"] != true || strings.Contains(join(got["reports"]), "CHANGED") ||
		got["effect"] != "Clear all reports marks 6 reports as seen; answers no approval or decision" {
		t.Errorf("an open fold changed under the reader: heading %q summary %q effect %q", got["heading"], got["summary"], got["effect"])
	}

	if err := chromedp.Run(ctx,
		chromedp.Click(`#bd-needs .bd-reports .acts button`, chromedp.ByQuery),
		chromedp.Poll(`!document.querySelector('#bd-needs .bd-reports') && document.querySelectorAll('#bd-needs > .bd-need').length === 2`, nil),
	); err != nil {
		t.Fatal(err)
	}
	if cleared != 1 {
		t.Errorf("the clear posted %d times, want once", cleared)
	}
	if got := probe("after the clear"); got["group"] != false || got["heading"] != "Needs you (2)" || len(got["asks"].([]any)) != 2 ||
		strings.Count(join(got["askLines"]), "plain=") != 2 {
		t.Errorf("after the clear: %v", got)
	}

	// Someone who cannot answer sees the reports, and no button. Nothing was
	// cleared here, or the stream would take the reports away again after 50 ms.
	answer, cleared = false, 0
	needs = []any{needsApproval, needsQuestion, reportRow(1, "Report one")}
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		clickStill(`bashy-needs button.plan`),
		chromedp.WaitVisible(`#bd-needs .bd-reports`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if got := probe("read-only"); got["group"] != true || join(got["buttons"]) != "" || got["reportControls"] != float64(0) ||
		got["signIns"] != float64(1) {
		t.Errorf("read-only: %v", got)
	}
	assertNoJSErrors(t, "reports stand apart", errs())
}

// The owner's main wish: in plain words, what happens. A request shows the
// effect and the cost its requester declared, and the risk it carries. An
// answer says what it is a yes or a no to. A requester who gave none of that
// is quoted as such, and the person is offered to ask; with no asker to
// address, there is nothing to offer. A default is not applied by itself, and
// says so when the request has a deadline.
func TestDOMSprintNeedsYouSaysWhatHappens(t *testing.T) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	needs := []any{
		map[string]any{"id": "deploy-1", "short": "deploy-1", "kind": "approval", "title": "Deploy the check-in hotfix",
			"state": "open", "urgency": "normal", "age_seconds": 60, "from": "agent-one", "answer": "bashy approve allow deploy-1",
			"risk": []any{"deploy"}, "effects": []any{"writes to the test machine"},
			"fields": []any{map[string]any{"name": "cost", "value": 5, "unit": "usd"}, map[string]any{"name": "duration", "value": 2, "unit": "h"}}},
		map[string]any{"id": "6c24a69d", "short": "6c24a69d", "kind": "decision", "title": "Drive Duet through your browser?",
			"state": "open", "urgency": "normal", "age_seconds": 0, "from": "agent-one", "recommend": "sheet", "default": "sheet",
			"deadline": time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339), "answer": "bashy approve allow 6c24a69d --option sheet",
			"options": []any{
				map[string]any{"id": "drive", "name": "Drive Duet through my browser anyway"},
				map[string]any{"id": "sheet", "name": "I type them myself from the prompt list"}}},
		map[string]any{"id": "bare-1", "short": "bare-1", "kind": "action", "title": "Run the nightly job",
			"state": "open", "urgency": "normal", "age_seconds": 60, "answer": "bashy approve allow bare-1"},
	}
	answer := true
	base, ctx, errs := domEnvWrapped(t, Options{}, reportsBoard(&needs, &answer, new(int)))
	const read = `JSON.stringify((() => {
		const row = (id) => document.querySelector('#bd-needs .bd-need[data-need-id="' + id + '"]');
		const r1 = row('deploy-1'), r2 = row('6c24a69d'), r3 = row('bare-1');
		const under = (b, a) => !!b && !!a && b.getBoundingClientRect().top >= a.getBoundingClientRect().bottom - 1;
		return {
			deploy: { facts: [...r1.querySelectorAll(':scope > .meta')].map(m => m.textContent.trim()),
				askBack: r1.querySelectorAll('a.ask-back').length,
				allow: r1.querySelector('.plain').textContent, deny: r1.querySelector('.decline').textContent },
			owner: { label: r2.querySelector('button').textContent, noteOwnLine: under(r2.querySelector('.note'), r2.querySelector('.key')),
				note: r2.querySelector('.note')?.textContent },
			bare: { what: r3.querySelector('.what').textContent, askBack: r3.querySelectorAll('a.ask-back').length,
				allow: r3.querySelector('.plain').textContent },
		};
	})())`
	var raw string
	if err := chromedp.Run(ctx,
		chromedp.Navigate(base+"/sprint/"),
		clickStill(`bashy-needs button.plan`),
		chromedp.WaitVisible(`#bd-needs .bd-need button`, chromedp.ByQuery),
		chromedp.Evaluate(read, &raw),
	); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Deploy struct {
			Facts   []string `json:"facts"`
			AskBack float64  `json:"askBack"`
			Allow   string   `json:"allow"`
			Deny    string   `json:"deny"`
		} `json:"deploy"`
		Owner struct {
			Label       string `json:"label"`
			NoteOwnLine bool   `json:"noteOwnLine"`
			Note        string `json:"note"`
		} `json:"owner"`
		Bare struct {
			What    string  `json:"what"`
			AskBack float64 `json:"askBack"`
			Allow   string  `json:"allow"`
		} `json:"bare"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("probe: %v (%s)", err, raw)
	}
	if facts := strings.Join(got.Deploy.Facts, "|"); !strings.Contains(facts, "risk deploy") ||
		!strings.Contains(facts, "Effect: writes to the test machine") || !strings.Contains(facts, "Cost: 5 usd · declares duration 2 h") {
		t.Errorf("the request does not say what happens: %q", facts)
	}
	if got.Deploy.AskBack != 0 || got.Deploy.Allow != "Allow yes to: Deploy the check-in hotfix" || got.Deploy.Deny != "Deny no to: Deploy the check-in hotfix" {
		t.Errorf("answers: ask-back %v allow %q deny %q", got.Deploy.AskBack, got.Deploy.Allow, got.Deploy.Deny)
	}
	if want := "Default: sheet nothing is chosen until you answer I type them myself from the prompt list"; got.Owner.Label != want ||
		got.Owner.NoteOwnLine != true || got.Owner.Note != "nothing is chosen until you answer" {
		t.Errorf("the default's mark: %q (own line %v, note %q)", got.Owner.Label, got.Owner.NoteOwnLine, got.Owner.Note)
	}
	if got.Bare.What != "The agent gave no details" || got.Bare.AskBack != 0 || got.Bare.Allow != "Allow yes to: Run the nightly job" {
		t.Errorf("a request without details or asker: %q %v %q", got.Bare.What, got.Bare.AskBack, got.Bare.Allow)
	}
	assertNoJSErrors(t, "says what happens", errs())
}
