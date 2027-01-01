//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/team"
)

type badgeStewardHost struct{ dashboardSteward }

func (*badgeStewardHost) Status(context.Context) (meet.StewardStatus, error) {
	return meet.StewardStatus{
		Running: true,
		Seat:    "live",
		Agent:   "reed",
		Badge:   team.NewBadge(badgeLabels["reed"], "steward"),
		Agents: []meet.StewardAgentOption{
			{Name: "reed", Tool: "codex", Model: "astra", Band: 4, Current: true, Badge: team.NewBadge(badgeLabels["reed"], "steward")},
			{Name: "lark", Tool: "claude", Model: "sonnet", Band: 3, Badge: team.NewBadge(badgeLabels["lark"], "manager")},
			{Name: "finch", Tool: "muse", Badge: team.NewBadge(fleet.AgentLabel{Nick: "Finch"})},
		},
	}, nil
}

// A-185 / A-186: New-room dialog in Meet loads dashboard.js safely and renders
// the shared role and level mark (with interactive card), plus plain-word
// fallback when dashboard.js is absent.
func TestDOMMeetNewRoomBadges(t *testing.T) {
	agents := []meet.AgentOption{
		{Name: "reed", Nick: "Reed", Band: 4, Available: true, Badge: team.NewBadge(badgeLabels["reed"], "steward")},
		{Name: "lark", Nick: "Lark", Band: 3, Available: true, Badge: team.NewBadge(badgeLabels["lark"], "manager")},
		{Name: "finch", Nick: "Finch", Available: true, Badge: team.NewBadge(fleet.AgentLabel{Nick: "Finch"})},
	}
	blockDashboard := false
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/meet/api/agents":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(agents)
				return
			case "/meet/api/rooms":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("[]"))
				return
			case "/meet/api/dms":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte("[]"))
				return
			case "/dashboard.js":
				if blockDashboard {
					http.NotFound(w, r)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	})
	defer func() { assertNoJSErrors(t, "meet new-room badges", errs()) }()

	const cardText = `(() => {
		const c = document.querySelector('#agent-card');
		if (!c || c.hidden) return '';
		const r = c.getBoundingClientRect();
		return (r.left < 0 || r.top < 0 || r.right > innerWidth || r.bottom > innerHeight ? 'CUT OFF ' : '') + c.innerText.replace(/\s+/g, ' ');
	})()`

	openDialog := func(width int64) chromedp.Action {
		actions := chromedp.Tasks{}
		if width < 1024 {
			actions = append(actions,
				chromedp.WaitVisible(`button[aria-label="Open rooms and members"]`, chromedp.ByQuery),
				chromedp.Click(`button[aria-label="Open rooms and members"]`, chromedp.ByQuery),
			)
		}
		actions = append(actions,
			chromedp.Poll(`(() => {
				const btn = [...document.querySelectorAll('button')].find(b => b.offsetWidth && b.textContent.includes('New meeting'));
				if (!btn) return false;
				btn.click();
				return true;
			})()`, nil),
		)
		return actions
	}

	for _, tc := range []struct {
		width int64
		theme string
	}{{1280, "light"}, {390, "dark"}} {
		name := fmt.Sprintf("%d-%s", tc.width, tc.theme)
		var listText, ownerText, optionTexts, card, cardAfterEsc string
		var dialogOpen, nested bool
		if err := chromedp.Run(ctx,
			themed(tc.theme),
			chromedp.EmulateViewport(tc.width, 900),
			chromedp.Navigate(base+"/meet/"),
			openDialog(tc.width),
			chromedp.WaitVisible(`[data-testid="new-room-agent-badges"] button.agent-badge`, chromedp.ByQuery),
			chromedp.Evaluate(`document.querySelector('[data-testid="new-room-agent-badges"]').innerText.replace(/\s+/g, ' ')`, &listText),
			chromedp.Evaluate(`[...document.querySelectorAll('#room-agents option')].map(o => o.textContent).join(' | ')`, &optionTexts),
			chromedp.Evaluate(`!!document.querySelector('button button')`, &nested),
			chromedp.SetValue(`#room-owner`, "reed", chromedp.ByQuery),
			chromedp.WaitVisible(`[data-testid="new-room-owner-badge"] button.agent-badge`, chromedp.ByQuery),
			chromedp.Evaluate(`document.querySelector('[data-testid="new-room-owner-badge"]').innerText.replace(/\s+/g, ' ')`, &ownerText),
			chromedp.Click(`[data-testid="new-room-owner-badge"] button.agent-badge`, chromedp.ByQuery),
			chromedp.Evaluate(cardText, &card),
			chromedp.KeyEvent(kb.Escape),
			chromedp.Evaluate(cardText, &cardAfterEsc),
			chromedp.Evaluate(`!!document.querySelector('[data-slot="dialog-content"]')`, &dialogOpen),
		); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if nested {
			t.Errorf("%s: nested button inside button", name)
		}
		if !strings.Contains(listText, "Steward") || !strings.Contains(listText, "L4") || !strings.Contains(listText, "measured") || !strings.Contains(listText, "Level not known") {
			t.Errorf("%s: agent badge list = %q", name, listText)
		}
		if !strings.Contains(ownerText, "Reed · Codex · Astra") || !strings.Contains(ownerText, "Steward") {
			t.Errorf("%s: owner badge = %q", name, ownerText)
		}
		if strings.Contains(optionTexts, "· L3 ·") || !strings.Contains(optionTexts, "L3 estimate") || !strings.Contains(optionTexts, "Level not known") {
			t.Errorf("%s: option texts = %q", name, optionTexts)
		}
		if !strings.Contains(card, "Reed · Steward · Leads and reviews") || !strings.Contains(card, "Accepted the first time: not known yet.") || strings.Contains(card, "CUT OFF") {
			t.Errorf("%s: card = %q", name, card)
		}
		if cardAfterEsc != "" || !dialogOpen {
			t.Errorf("%s: Escape should close card (%q) while keeping dialog open (%v)", name, cardAfterEsc, dialogOpen)
		}
	}

	// Plain-word fallback when dashboard.js is unavailable (A-186).
	blockDashboard = true
	var fallbackText string
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/meet/"),
		openDialog(1280),
		chromedp.WaitVisible(`[data-testid="new-room-agent-badges"]`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-testid="new-room-agent-badges"]').innerText.replace(/\s+/g, ' ')`, &fallbackText),
	); err != nil {
		t.Fatalf("fallback: %v", err)
	}
	if !strings.Contains(fallbackText, "Steward · L4 measured") || !strings.Contains(fallbackText, "Sprint manager · L3 estimate") || !strings.Contains(fallbackText, "Level not known") {
		t.Errorf("plain-word fallback = %q", fallbackText)
	}
}

// A-185 / A-186: Steward controls bar and dashboard gear line show the shared
// role and level badge instead of raw L+band.
func TestDOMStewardLineBadges(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())

	oldHost, oldDashboard := meet.StewardHost, meet.StewardDashboard
	t.Cleanup(func() { meet.StewardHost, meet.StewardDashboard = oldHost, oldDashboard })
	meet.StewardHost = &badgeStewardHost{}

	snapshot := map[string]any{
		"gauges": []map[string]any{},
		"panels": []board.PanelView{
			{
				ID:      "steward",
				Title:   "Steward",
				Columns: []string{"holder", "epoch", "kept", "running", "agent", "tool", "model", "band", "shape_auto", "session", "duties"},
				Rows:    [][]string{{"reed", "3", "true", "true", "reed", "codex", "astra", "4", "false", "null", "[]"}},
				Badges:  []*team.Badge{team.NewBadge(badgeLabels["reed"], "steward")},
			},
		},
	}
	meet.StewardDashboard = func(ctx context.Context) http.Handler {
		next := stewardDashboardServer(ctx).stewardHandler()
		mux := http.NewServeMux()
		mux.Handle("/", next)
		mux.HandleFunc("GET /api/sprint/stream", func(w http.ResponseWriter, r *http.Request) {
			writeStreamSnapshot(w, snapshot)
			<-r.Context().Done()
		})
		mux.HandleFunc("GET /api/sprint", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, snapshot)
		})
		mux.HandleFunc("GET /api/steward/trip", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, map[string]any{})
		})
		return mux
	}

	base, ctx, errs := domEnvWrapped(t, Options{}, func(http.Handler) http.Handler {
		return meet.Handler(t.Context())
	})
	defer func() { assertNoJSErrors(t, "steward line badges", errs()) }()

	var panelLine, gearLine, optionTexts, choiceBadge, card string
	if err := chromedp.Run(ctx,
		chromedp.EmulateViewport(1280, 900),
		chromedp.Navigate(base+"/?app=steward"),
		chromedp.WaitVisible(`section[aria-label="Steward controls"] button.agent-badge`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-testid="steward-gear-line"] button.agent-badge`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('section[aria-label="Steward controls"]').innerText.replace(/\s+/g, ' ')`, &panelLine),
		chromedp.Evaluate(`document.querySelector('[data-testid="steward-gear-line"]').innerText.replace(/\s+/g, ' ')`, &gearLine),
		chromedp.Evaluate(`[...document.querySelectorAll('#steward-agent option')].map(o => o.textContent).join(' | ')`, &optionTexts),
		chromedp.Click(`[data-testid="steward-gear-line"] button.agent-badge`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('#agent-card')?.innerText.replace(/\s+/g, ' ') || ''`, &card),
		chromedp.KeyEvent(kb.Escape),
		chromedp.SetValue(`#steward-agent`, "lark", chromedp.ByQuery),
		chromedp.WaitVisible(`[data-key="steward-choice:lark"] button.agent-badge`, chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('[data-key="steward-choice:lark"]').innerText.replace(/\s+/g, ' ')`, &choiceBadge),
	); err != nil {
		var body string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`document.body.innerText.slice(0,2000)`, &body))
		t.Fatalf("steward badges: %v\n%s", err, body)
	}
	if !strings.Contains(panelLine, "Running on Reed") || !strings.Contains(panelLine, "Steward") || !strings.Contains(panelLine, "L4") || !strings.Contains(panelLine, "measured") {
		t.Errorf("steward panel line = %q", panelLine)
	}
	if !strings.Contains(gearLine, "Reed · Codex · Astra") || !strings.Contains(gearLine, "Steward") || !strings.Contains(gearLine, "measured") {
		t.Errorf("steward gear line = %q", gearLine)
	}
	if strings.Contains(optionTexts, ", L4)") || strings.Contains(optionTexts, ", L3)") || !strings.Contains(optionTexts, "L3 estimate") || !strings.Contains(optionTexts, "Level not known") {
		t.Errorf("steward agent options = %q", optionTexts)
	}
	if !strings.Contains(choiceBadge, "Sprint manager") || !strings.Contains(choiceBadge, "L3") || !strings.Contains(choiceBadge, "estimate") {
		t.Errorf("selected steward candidate badge = %q", choiceBadge)
	}
	if !strings.Contains(card, "Reed · Steward · Leads and reviews") || !strings.Contains(card, "Accepted the first time: not known yet.") {
		t.Errorf("steward gear card = %q", card)
	}
}
