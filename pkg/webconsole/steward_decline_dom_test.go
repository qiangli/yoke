//go:build verifydom

package webconsole

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

func TestDOMStewardDecline(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		steward, relay            bool
		selector, verdict, option string
	}{
		{"direct no", true, false, `#bd-needs button.opt:nth-of-type(2)`, "deny", "deny"},
		{"relay decline", true, true, `#bd-needs .decline button`, "deny", ""},
		{"ordinary option", false, false, `#bd-needs button.opt:nth-of-type(2)`, "allow", "deny"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubFilterBoard(t)
			isolateNeedsStore(t)
			var mu sync.Mutex
			var posted []map[string]any
			received := make(chan struct{}, 1)
			need := map[string]any{"id": "req-decline", "short": "decline", "kind": "approval", "title": "Question", "state": "open", "urgency": "normal", "steward_question": tc.steward, "steward_relay": tc.relay, "options": []any{map[string]any{"id": "allow", "name": "Yes"}, map[string]any{"id": "deny", "name": "No"}}}
			base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodGet && (r.URL.Path == "/api/sprint/stream" || r.URL.Path == "/api/sprint") {
						v := boardMapThrough(next, r)
						v["can_answer"] = true
						v["needs_you"] = []any{need}
						delete(v, "outposts")
						if r.URL.Path == "/api/sprint/stream" {
							writeStreamSnapshot(w, v)
							<-r.Context().Done()
							return
						}
						_ = json.NewEncoder(w).Encode(v)
						return
					}
					if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/sprint/needs/") {
						var body map[string]any
						_ = json.NewDecoder(r.Body).Decode(&body)
						mu.Lock()
						posted = append(posted, body)
						mu.Unlock()
						received <- struct{}{}
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(`{"ok":true}`))
						return
					}
					next.ServeHTTP(w, r)
				})
			})
			var disabled bool
			if err := chromedp.Run(ctx, chromedp.Navigate(base+"/sprint/"), clickStill(`bashy-needs button.plan`), chromedp.WaitVisible(`#bd-needs button.opt`, chromedp.ByQuery), chromedp.Evaluate(`document.querySelector("#bd-needs button.opt").disabled`, &disabled), chromedp.Click(tc.selector, chromedp.ByQuery), chromedp.Poll(`document.querySelector(`+"`"+tc.selector+"`"+`).disabled`, nil)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-received:
			case <-time.After(5 * time.Second):
				t.Fatal("answer was not posted")
			}
			if disabled != tc.relay {
				t.Errorf("Yes disabled = %v, want %v", disabled, tc.relay)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(posted) != 1 || posted[0]["verdict"] != tc.verdict || posted[0]["option"] != tc.option {
				t.Errorf("posted = %v", posted)
			}
			assertNoJSErrors(t, tc.name, errs())
		})
	}
}
