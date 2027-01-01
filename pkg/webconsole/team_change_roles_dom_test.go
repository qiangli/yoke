//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// A-191: both entry points lead to a confirmed choice with a full team, across
// all three roles at desktop and narrow widths, including an empty steward row
// placed after managers (db7bd1421a48) and busy-member warning/refusal.
func TestTeamChangeRoles(t *testing.T) {
	var mu sync.Mutex
	var assistantHolder, stewardHolder, managerHolder string
	var readOnly bool

	members := make([]map[string]any, 30)
	for i := range members {
		name := fmt.Sprintf("member%02d", i)
		members[i] = map[string]any{"name": name, "nick": name, "agent_key": name, "state": "free"}
	}
	members[0]["state"] = "working"
	members[0]["working"] = true
	members[0]["leased"] = true
	members[0]["task"] = "Check the seed order"
	members[0]["since"] = "2027-01-01T08:00:00Z"

	roleOptions := func(role string) map[string]any {
		mu.Lock()
		defer mu.Unlock()
		opts := make([]map[string]any, 30)
		for i := range opts {
			name := fmt.Sprintf("member%02d", i)
			o := map[string]any{"name": name, "label": name}
			if role == "conductor:12" && i == 0 {
				o["reason"] = "Busy with other work: Check the seed order. End its work under Members first, or wait until it finishes."
			} else if i == 0 {
				o["warning"] = "Currently working on Check the seed order."
			}
			opts[i] = o
		}
		res := map[string]any{"options": opts}
		if role == "steward" && stewardHolder == "" {
			res["confirm"] = "7"
		}
		return res
	}

	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				mu.Lock()
				ro := readOnly
				a, st, m := assistantHolder, stewardHolder, managerHolder
				mu.Unlock()
				canChange := !ro
				// Empty steward stands after managers (db7bd1421a48) and stays choosable.
				chain := []any{
					map[string]any{"role": "owner", "kind": "owner", "name": "You"},
					map[string]any{"role": "assistant", "kind": "assistant", "reports_to": "owner", "name": a, "member": a, "can_change": canChange},
					map[string]any{"role": "conductor:12", "kind": "manager", "sprint": 12, "sprint_title": "Plan the garden", "reports_to": "assistant", "name": m, "member": m, "can_change": canChange},
					map[string]any{"role": "steward", "kind": "steward", "reports_to": "assistant", "name": st, "member": st, "can_change": canChange},
				}
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "read_only": ro, "members": members, "chain": chain})
			case "/api/team/role":
				if r.Method == http.MethodGet {
					json.NewEncoder(w).Encode(roleOptions(r.URL.Query().Get("role")))
					return
				}
				var body struct {
					Role    string `json:"role"`
					Name    string `json:"name"`
					Confirm string `json:"confirm"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				mu.Lock()
				switch body.Role {
				case "assistant":
					assistantHolder = body.Name
				case "steward":
					if body.Confirm != "7" {
						mu.Unlock()
						w.WriteHeader(http.StatusBadRequest)
						json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "Type the number shown to confirm."})
						return
					}
					stewardHolder = body.Name
				case "conductor:12":
					managerHolder = body.Name
				}
				mu.Unlock()
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "message": "Role changed"})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})

	wait := func(s string) chromedp.Action {
		return chromedp.Poll(s, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(5*time.Second))
	}
	shot := func(name string) chromedp.Action {
		return chromedp.ActionFunc(func(ctx context.Context) error {
			dir := os.Getenv("TEAM_SCREENSHOT_DIR")
			if dir == "" {
				return nil
			}
			var buf []byte
			if err := chromedp.CaptureScreenshot(&buf).Do(ctx); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, name+".png"), buf, 0o644)
		})
	}

	for _, vp := range []struct {
		name  string
		width int64
		theme string
	}{
		{"desktop-light", 1440, "light"},
		{"narrow-dark", 390, "dark"},
	} {
		mu.Lock()
		assistantHolder, stewardHolder, managerHolder, readOnly = "", "", "", false
		mu.Unlock()

		var confirmText, refusedText string
		var overflowWork, overflowChain, refusedHasBtn bool
		if err := chromedp.Run(ctx,
			themed(vp.theme),
			chromedp.EmulateViewport(vp.width, 900),
			chromedp.Navigate(base+"/team/"),
			wait(`document.querySelector('[data-view="work"]').getAttribute('aria-pressed') === 'true'`),
			chromedp.WaitVisible("#team-work .tm-change-roles", chromedp.ByQuery),
			chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &overflowWork),
			shot("roles-work-"+vp.name),
			chromedp.ActionFunc(func(ctx context.Context) error {
				if os.Getenv("TEAM_SCREENSHOT_DIR") == "" {
					return nil
				}
				alt := "dark"
				if vp.theme == "dark" {
					alt = "light"
				}
				return chromedp.Run(ctx, themed(alt), shot(fmt.Sprintf("roles-work-%d-%s", vp.width, alt)), themed(vp.theme))
			}),

			// Assignments -> Organization
			chromedp.Click("#team-work .tm-change-roles", chromedp.ByQuery),
			wait(`!document.querySelector('#team-chain').hidden`),
			chromedp.Evaluate(`document.documentElement.scrollWidth > innerWidth`, &overflowChain),

			// 1. Assistant: busy member can be chosen after a plain warning naming its work.
			chromedp.Click(`.tm-row[data-role="assistant"] .tm-btn`, chromedp.ByQuery),
			wait(`document.querySelectorAll('.tm-choice').length === 30`),
			chromedp.Click(`.tm-choice[data-member="member00"] .tm-btn`, chromedp.ByQuery),
			chromedp.WaitVisible("#team-confirm", chromedp.ByQuery),
			chromedp.Text("#team-confirm-text", &confirmText, chromedp.ByQuery),
			shot("roles-warn-"+vp.name),
			chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
			wait(`(r=>!r.querySelector('.tm-choice')&&!!r.querySelector('.tm-row-main .tm-name')?.textContent.includes('member00'))(document.querySelector('.tm-row[data-role="assistant"]'))`),

			// Members (30 cards) -> Organization
			chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
			chromedp.WaitVisible("#team-members-roles", chromedp.ByQuery),
			wait(`document.querySelectorAll('#team-list .tm-card').length === 30`),
			chromedp.Click("#team-members-roles", chromedp.ByQuery),
			wait(`!document.querySelector('#team-chain').hidden`),

			// 2. Vacant steward standing after managers stays choosable and asks for its number.
			chromedp.Click(`.tm-row[data-role="steward"] .tm-btn`, chromedp.ByQuery),
			wait(`document.querySelectorAll('.tm-choice').length === 30`),
			chromedp.Click(`.tm-choice[data-member="member28"] .tm-btn`, chromedp.ByQuery),
			chromedp.WaitVisible("#team-confirm-number", chromedp.ByQuery),
			chromedp.SendKeys("#team-confirm-input", "7", chromedp.ByQuery),
			chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
			wait(`(r=>!r.querySelector('.tm-choice')&&!!r.querySelector('.tm-row-main .tm-name')?.textContent.includes('member28'))(document.querySelector('.tm-row[data-role="steward"]'))`),

			// 3. Sprint manager: busy leased member keeps refusal + what to do; free member succeeds.
			chromedp.Click(`.tm-row[data-role="conductor:12"] .tm-btn`, chromedp.ByQuery),
			wait(`document.querySelectorAll('.tm-choice').length === 30`),
			chromedp.Text(`.tm-choice[data-member="member00"]`, &refusedText, chromedp.ByQuery),
			chromedp.Evaluate(`!!document.querySelector('.tm-choice[data-member="member00"] .tm-btn')`, &refusedHasBtn),
			shot("roles-chain-"+vp.name),
			chromedp.ActionFunc(func(ctx context.Context) error {
				if os.Getenv("TEAM_SCREENSHOT_DIR") == "" {
					return nil
				}
				alt := "dark"
				if vp.theme == "dark" {
					alt = "light"
				}
				return chromedp.Run(ctx, themed(alt), shot(fmt.Sprintf("roles-chain-%d-%s", vp.width, alt)), themed(vp.theme))
			}),
			chromedp.Click(`.tm-choice[data-member="member29"] .tm-btn`, chromedp.ByQuery),
			chromedp.WaitVisible("#team-confirm", chromedp.ByQuery),
			chromedp.Click("#team-confirm-yes", chromedp.ByQuery),
			wait(`(r=>!r.querySelector('.tm-choice')&&!!r.querySelector('.tm-row-main .tm-name')?.textContent.includes('member29'))(document.querySelector('.tm-row[data-role="conductor:12"]'))`),
		); err != nil {
			t.Fatalf("%s: %v", vp.name, err)
		}
		if overflowWork || overflowChain {
			t.Fatalf("%s: horizontal overflow work=%v chain=%v", vp.name, overflowWork, overflowChain)
		}
		if !strings.Contains(confirmText, "Currently working on Check the seed order.") {
			t.Fatalf("%s: confirm text missing busy warning: %q", vp.name, confirmText)
		}
		if refusedHasBtn || !strings.Contains(refusedText, "End its work under Members first") {
			t.Fatalf("%s: leased manager refusal btn=%v text=%q", vp.name, refusedHasBtn, refusedText)
		}
		mu.Lock()
		gotA, gotSt, gotM := assistantHolder, stewardHolder, managerHolder
		mu.Unlock()
		if gotA != "member00" || gotSt != "member28" || gotM != "member29" {
			t.Fatalf("%s: holders assistant=%q steward=%q manager=%q", vp.name, gotA, gotSt, gotM)
		}
	}

	// Read-only phone view hides Change roles on Assignments and Members.
	mu.Lock()
	readOnly = true
	mu.Unlock()
	var workBtnHidden, membersBtnHidden bool
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(390, 900),
		chromedp.Navigate(base+"/team/"),
		wait(`document.querySelector('[data-view="work"]').getAttribute('aria-pressed') === 'true'`),
		chromedp.Evaluate(`document.querySelector('#team-work .tm-change-roles').hidden`, &workBtnHidden),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#team-members-roles').hidden`, &membersBtnHidden),
	); err != nil {
		t.Fatal(err)
	}
	if !workBtnHidden || !membersBtnHidden {
		t.Fatalf("phone still sees Change roles: workHidden=%v membersHidden=%v", workBtnHidden, membersBtnHidden)
	}
	if e := errs(); len(e) > 0 {
		t.Fatal(strings.Join(e, ", "))
	}
}
