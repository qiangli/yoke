//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/ask"
)

// A request card takes a long reason, and opens the chat with the asker with a
// reference that is written but not sent. The request stays open.
func TestNeedsDiscuss(t *testing.T) {
	for _, size := range []struct {
		name          string
		width, height int64
	}{{"phone", 390, 844}, {"desktop", 1280, 900}} {
		t.Run(size.name, func(t *testing.T) { needsDiscuss(t, size.width, size.height) })
	}
}

func needsDiscuss(t *testing.T, width, height int64) {
	stubFilterBoard(t)
	isolateNeedsStore(t)
	r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Ship the check-in hotfix?",
		Options: []ask.ApprovalOption{{ID: "ship", Name: "Ship now"}, {ID: "hold"}}, Recommend: "ship"})
	var gone atomic.Bool
	var writes, age atomic.Int32
	update := make(chan struct{}, 1)
	base, ctx, errs := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		board := func(req *http.Request) map[string]any {
			v := boardMapThrough(next, req)
			v["can_answer"] = true
			delete(v, "outposts")
			for _, n := range v["needs_you"].([]any) {
				n.(map[string]any)["age_seconds"] = 60 * (1 + int(age.Load()))
			}
			return v
		}
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPost && (strings.Contains(req.URL.Path, "/needs/") || strings.HasPrefix(req.URL.Path, "/api/today/chat")) {
				writes.Add(1)
			}
			switch {
			case req.URL.Path == "/api/sprint/stream":
				writeStreamSnapshot(w, board(req))
				select {
				case <-update:
					age.Add(1)
					writeStreamSnapshot(w, board(req))
				case <-req.Context().Done():
					return
				}
				<-req.Context().Done()
			case req.Method == http.MethodGet && req.URL.Path == "/api/sprint/needs":
				v := board(req.Clone(req.Context()))
				json.NewEncoder(w).Encode(v)
			case req.URL.Path == "/api/today/chat/messages":
				seats := []any{map[string]any{"id": "assistant", "agent_key": "as", "name": "Ada", "live": true}}
				if !gone.Load() {
					seats = append(seats, map[string]any{"id": "manager:1", "agent_key": "mg", "name": "mgr-741", "live": true})
				}
				json.NewEncoder(w).Encode(map[string]any{"seats": seats, "messages": []any{}})
			default:
				next.ServeHTTP(w, req)
			}
		})
	})
	const card = `#bd-needs .bd-need`
	const box = card + ` textarea`
	typed := strings.Repeat("one more line of the reason\n", 9) + "last"
	quoted := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	poll := func(expr string) chromedp.Action {
		return chromedp.Poll(expr, nil, chromedp.WithPollingTimeout(10*time.Second))
	}
	kept := poll(`document.querySelector('` + box + `')?.value === ` + quoted(typed))
	reference := `About your request "Ship the check-in hotfix?" (#` + r.ID[:8] + `): `
	written := poll(`document.querySelector('#today-chat-input')?.value === ` + quoted(reference))
	var look struct {
		Rows                    int
		Font, Box, Wide, Tall   float64
		Resize, Words, Overflow string
	}
	var start, grown, half float64
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(width, height),
		chromedp.Navigate(base+"/sprint/#needs"),
		chromedp.WaitVisible(box, chromedp.ByQuery),
		chromedp.Evaluate(`(() => { const t = document.querySelector('`+box+`'), a = document.querySelector('`+card+` a.discuss'),
			s = getComputedStyle(t), r = a.getBoundingClientRect();
			return {Rows: t.rows, Font: parseFloat(s.fontSize), Box: t.offsetHeight, Wide: r.width, Tall: r.height,
				Resize: s.resize, Words: a.innerText.trim(), Overflow: ''}; })()`, &look),
		chromedp.Evaluate(`document.querySelector('`+box+`').offsetHeight`, &start),
		chromedp.SendKeys(box, typed, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('`+box+`').offsetHeight`, &grown),
		chromedp.Evaluate(`innerHeight / 2`, &half),
	); err != nil {
		t.Fatal(err)
	}
	if look.Rows != 3 || look.Font < 16 || look.Resize != "vertical" || look.Wide < 120 || look.Tall > 100 || look.Tall < 44 || look.Words != "Discuss with mgr-741" {
		t.Errorf("card = %+v", look)
	}
	if grown <= start || grown > half+1 {
		t.Errorf("box height %v after typing, was %v, half the screen is %v", grown, start, half)
	}
	update <- struct{}{}
	if err := chromedp.Run(ctx,
		// An update that arrives while the person is elsewhere on the page.
		chromedp.Evaluate(`document.activeElement.blur()`, nil),
		chromedp.Sleep(300*time.Millisecond), kept,
		chromedp.Evaluate(`document.querySelector('`+card+`').scrollIntoView()`, nil),
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery),
		written,
		poll(`document.querySelector('#today-chat-agent').innerText.includes('mgr-741')`),
		// The page beside the chat has filled by now; the field is still in view.
		chromedp.Sleep(time.Second),
		poll(`(() => { const r = document.querySelector('#today-chat-input').getBoundingClientRect(); return r.top > 0 && r.bottom <= innerHeight; })()`),
		// Not NavigateBack: a page restored whole fires no load event to wait
		// for, and its elements are not new ones to the driver.
		chromedp.Evaluate(`history.back()`, nil),
		chromedp.Sleep(time.Second),
		kept,
		poll(`(() => { const r = document.querySelector('`+card+`')?.getBoundingClientRect(); return !!r && r.height > 0 && r.top < innerHeight && r.bottom > 0; })()`),
	); err != nil {
		var where string
		chromedp.Run(ctx, chromedp.Evaluate(`location.href + ' | ' + (document.querySelector('#today-chat-input')?.value ?? '-') + ' | ' + document.body.innerText.slice(0, 600)`, &where))
		t.Fatal(err, " at ", where)
	}
	// The asker that no longer runs is said so, and its manager offered.
	gone.Store(true)
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`sessionStorage.clear()`, nil),
		chromedp.Navigate(base+"/sprint/#needs"),
		clickStill(card+` a.discuss`),
		chromedp.WaitVisible(`#today-chat-input`, chromedp.ByQuery),
		poll(`document.querySelector('#today-chat-notice')?.innerText.includes('mgr-741 is not running now.')`),
		clickStill(`#today-chat-boss`),
		written,
		poll(`document.querySelector('#today-chat-agent').innerText.includes('Ada')`),
	); err != nil {
		t.Fatal(err)
	}
	// On Today itself the chat opens where the person is.
	gone.Store(false)
	if err := chromedp.Run(ctx,
		chromedp.Evaluate(`sessionStorage.clear()`, nil),
		chromedp.Navigate(base+"/today/"),
		poll(`!!document.querySelector('#today-needs .discuss')?.offsetParent`),
		chromedp.Evaluate(`window.stayed = true`, nil),
		clickStill(`#today-needs .discuss`),
		written,
		poll(`window.stayed === true`),
	); err != nil {
		t.Fatal(err)
	}
	if open, err := ask.PendingNeeds(); err != nil || len(open) != 1 || writes.Load() != 0 {
		t.Errorf("pending = %d (%v), writes = %d; want the request open and nothing sent", len(open), err, writes.Load())
	}
	assertNoJSErrors(t, "needs discuss", errs())
}
