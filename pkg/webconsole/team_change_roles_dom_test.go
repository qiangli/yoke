//go:build verifydom

package webconsole

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A-191: both entry points lead to a confirmed choice with a full team.
func TestTeamChangeRoles(t *testing.T) {
	var holder string
	var mu sync.Mutex
	members := make([]map[string]any, 30)
	options := make([]map[string]any, 30)
	for i := range members {
		name := fmt.Sprintf("member%02d", i)
		members[i] = map[string]any{"name": name, "nick": name, "state": "free"}
		options[i] = map[string]any{"name": name, "label": name}
	}
	members[0]["state"] = "working"
	members[0]["working"] = true
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				mu.Lock()
				defer mu.Unlock()
				json.NewEncoder(w).Encode(map[string]any{"members": members, "chain": []any{map[string]any{"role": "owner", "kind": "owner", "name": "You"}, map[string]any{"role": "assistant", "kind": "assistant", "name": holder, "member": holder, "can_change": true}}})
			case "/api/team/role":
				if r.Method == http.MethodGet {
					json.NewEncoder(w).Encode(map[string]any{"options": options})
					return
				}
				var body struct {
					Name string `json:"name"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				holder = body.Name
				mu.Unlock()
				json.NewEncoder(w).Encode(map[string]any{"message": "Role changed"})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	wait := func(s string) chromedp.Action {
		return chromedp.Poll(s, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"),
		wait(`document.querySelector('[data-view="work"]').getAttribute('aria-pressed') === 'true'`),
		chromedp.WaitVisible("#team-work .tm-change-roles", chromedp.ByQuery),
		chromedp.Click("#team-work .tm-change-roles", chromedp.ByQuery),
		wait(`!document.querySelector('#team-chain').hidden`),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.WaitVisible("#team-members-roles", chromedp.ByQuery),
		wait(`document.querySelectorAll('#team-list .tm-card').length === 30`),
		chromedp.Click("#team-members-roles", chromedp.ByQuery),
		chromedp.Click(`.tm-row[data-role="assistant"] .tm-btn`, chromedp.ByQuery),
		wait(`document.querySelectorAll('.tm-choice').length === 30`),
		chromedp.Click(`.tm-choice[data-member="member29"] .tm-btn`, chromedp.ByQuery),
		chromedp.WaitVisible("#team-confirm", chromedp.ByQuery),
		chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
		wait(`document.querySelector('.tm-row[data-role="assistant"]').innerText.includes('member29')`),
	); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if holder != "member29" {
		t.Fatalf("holder = %q", holder)
	}
	if e := errs(); len(e) > 0 {
		t.Fatal(strings.Join(e, ", "))
	}
}
