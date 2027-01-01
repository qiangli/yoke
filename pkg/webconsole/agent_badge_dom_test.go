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
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/qiangli/yoke/pkg/board"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/team"
)

func badgeShot(name string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		dir := os.Getenv("BASHY_TEST_SHOTS")
		if dir == "" {
			return nil
		}
		var buf []byte
		if err := chromedp.CaptureScreenshot(&buf).Do(ctx); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "badge-"+name+".png"), buf, 0o644)
	})
}

func themed(theme string) chromedp.Action {
	return emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: theme}})
}

var badgeLabels = map[string]fleet.AgentLabel{
	"moss": {Nick: "Moss", Tool: "Claude Code", Model: "Opus", Level: 5},
	"reed": {Nick: "Reed", Tool: "Codex", Model: "Astra", Level: 4, Source: fleet.BandMeasured},
	"lark": {Nick: "Lark", Tool: "Claude Code", Model: "Sonnet", Level: 3},
	"wren": {Nick: "Wren", Tool: "Antigravity", Model: "Neon", Level: 2},
	"fern": {Nick: "Fern", Tool: "Muse", Model: "Ember", Level: 1},
	"kite": {Nick: "Kite", Tool: "Ycode", Level: 4, Source: fleet.BandCascade},
}

// The Team page shows each agent's role and level with the one shared part. The
// card behind it opens by click, mouse and keyboard, stays while the list is
// read again and is never cut off.
func TestAgentBadgeOnTeamPage(t *testing.T) {
	badge := func(name string, kinds ...string) *team.Badge { return team.NewBadge(badgeLabels[name], kinds...) }
	line := func(role, kind, name string, sprint int64, b *team.Badge) map[string]any {
		return map[string]any{"role": role, "kind": kind, "member": name, "name": "Name", "sprint": sprint, "badge": b, "running": true, "can_change": kind == "steward"}
	}
	chain := []any{
		map[string]any{"role": "owner", "kind": "owner", "name": "you"},
		line("assistant", "assistant", "moss", 0, badge("moss", "assistant", "manager")),
		line("steward", "steward", "", 0, team.NewBadge(fleet.AgentLabel{Nick: "An agent outside your team"}, "steward")),
		line("conductor:27", "manager", "reed", 27, badge("reed", "manager")),
		line("conductor:28", "manager", "lark", 28, badge("lark", "manager")),
		line("worker", "worker", "wren", 27, badge("wren", "worker")),
	}
	members := []any{}
	for _, name := range []string{"moss", "reed", "lark", "wren", "fern", "kite"} {
		kinds := map[string][]string{"moss": {"assistant", "manager"}, "reed": {"manager"}, "lark": {"manager"}, "wren": {"worker"}}[name]
		members = append(members, map[string]any{"name": name, "nick": badgeLabels[name].Nick, "agent_key": name, "label": badgeLabels[name].Text(),
			"band": badgeLabels[name].Level, "badge": badge(name, kinds...), "working": kinds != nil, "state": map[bool]string{true: "working", false: "free"}[kinds != nil]})
	}
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				json.NewEncoder(w).Encode(map[string]any{"ok": true, "chain": chain, "members": members,
					"addable": []any{map[string]any{"name": "fern", "nick": "Fern", "label": "Fern · Muse", "badge": badge("fern")}}})
				return
			case "/api/team/role":
				json.NewEncoder(w).Encode(map[string]any{"options": []any{map[string]any{"name": "kite", "label": "Kite", "badge": badge("kite")}}})
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	const read = `[...document.querySelectorAll(%q)].filter(n => n.offsetWidth).map(n => [n.dataset.role || '-', (d => (d.includes('l') ? '★' + (d.split('M').length - 2) : d.split('M').length - 1))(n.querySelector('.ab-level path')?.getAttribute('d') || ''), n.dataset.how, n.innerText.replace(/\s+/g, ' ')].join('|')).join('\n')`
	const wantChain = "assistant|★2|estimate|\nsteward|0|unknown|–\nmanager|★1|measured|\nmanager|3|estimate|\nworker|2|estimate|"
	const wantMembers = "assistant|★2|estimate|\nmanager|★1|measured|\nmanager|3|estimate|\nworker|2|estimate|\n-|1|estimate|\n-|★1|with help|X"
	const wantLegend = "Assistant Steward Manager Worker Level: L5 L4 L3 L2 L1 – not known, 9 marks"
	const card = `(() => { const c = document.querySelector('#agent-card'); if (!c || c.hidden) return ''; const r = c.getBoundingClientRect(); return (r.left < 0 || r.top < 0 || r.right > innerWidth || r.bottom > innerHeight ? 'CUT OFF ' : '') + c.innerText.replace(/\s+/g, ' '); })()`
	const overflow = `document.documentElement.scrollWidth > innerWidth`
	badgeOf := func(role string) string { return `[data-role="` + role + `"] button.agent-badge` }
	for _, width := range []int64{1280, 390} {
		for _, theme := range []string{"light", "dark"} {
			name := fmt.Sprintf("%d-%s", width, theme)
			var legend, inChain, inMembers, inWork, choice, two, below, outside, closed, label, expanded, colour string
			var wide [3]bool
			var assistantInk [8]bool
			if err := chromedp.Run(ctx, themed(theme), chromedp.EmulateViewport(width, 900), chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery),
				chromedp.WaitVisible("#team-chain-rows button.agent-badge", chromedp.ByQuery),
				chromedp.Evaluate(`(() => {
					const mark = document.querySelector('#team-chain-rows .agent-badge[data-role="assistant"] .ab-role path');
					const ink = (x, y) => mark.isPointInStroke(new DOMPoint(x, y));
					return [ink(3,12), ink(21,12), ink(12,5), ink(12,19), ink(9,12), ink(15,12), ink(12,12), ink(6,21)];
				})()`, &assistantInk),
				chromedp.Evaluate(`(n => n.innerText.trim().replace(/\s+/g, ' ') + ', ' + n.querySelectorAll('path').length + ' marks')(document.querySelector('#team-legend'))`, &legend),
				chromedp.Evaluate(fmt.Sprintf(read, "#team-chain-rows .agent-badge"), &inChain), chromedp.Evaluate(overflow, &wide[0]), badgeShot("chain-"+name),
				chromedp.Evaluate(`document.querySelector('`+badgeOf("assistant")+`').getAttribute('aria-label')`, &label),
				chromedp.Evaluate(`getComputedStyle(document.querySelector('`+badgeOf("assistant")+` .ab-role')).color`, &colour),
				chromedp.Click(badgeOf("assistant"), chromedp.ByQuery), chromedp.Evaluate(card, &two),
				chromedp.KeyEvent(kb.Escape), // on a phone the open card may lie over the next badge
				chromedp.Click(badgeOf("conductor:28"), chromedp.ByQuery), chromedp.Evaluate(card, &below), badgeShot("card-"+name),
				chromedp.Evaluate(`document.querySelector('`+badgeOf("conductor:28")+`').getAttribute('aria-expanded')`, &expanded),
				chromedp.KeyEvent(kb.Escape), // the open card may lie over the next badge
				chromedp.Click(badgeOf("steward"), chromedp.ByQuery), chromedp.Evaluate(card, &outside),
				chromedp.KeyEvent(kb.Escape), chromedp.Evaluate(card, &closed),
				chromedp.Click(`[data-role="steward"] .tm-btn`, chromedp.ByQuery), chromedp.WaitVisible(".tm-choice .agent-badge", chromedp.ByQuery),
				chromedp.Evaluate(fmt.Sprintf(read, ".tm-choice .agent-badge"), &choice),
				chromedp.Click(`[data-view="members"]`, chromedp.ByQuery), chromedp.Evaluate(fmt.Sprintf(read, "#team-list .agent-badge"), &inMembers), chromedp.Evaluate(overflow, &wide[1]), badgeShot("members-"+name),
				chromedp.Click(`[data-view="work"]`, chromedp.ByQuery), chromedp.Evaluate(fmt.Sprintf(read, "#team-work-rows .agent-badge"), &inWork), chromedp.Evaluate(overflow, &wide[2]), badgeShot("work-"+name),
			); err != nil {
				t.Fatal(name, err)
			}
			if assistantInk != ([8]bool{true, true, true, true, true, true, false, false}) {
				t.Errorf("%s: expected a box with two separate dots and no tail, got %v", name, assistantInk)
			}
			if inChain != wantChain || inMembers != wantMembers || inWork != wantMembers || choice != "-|★1|with help|X" {
				t.Errorf("%s:\n chain\n%s\n members\n%s\n work\n%s\n choice %s", name, inChain, inMembers, inWork, choice)
			}
			if legend != wantLegend {
				t.Errorf("%s: legend %q", name, legend)
			}
			if wide != [3]bool{} {
				t.Errorf("%s: a view is wider than the window: %v", name, wide)
			}
			for _, c := range []struct{ got, want string }{
				{two, "Moss · Personal assistant · Top level Roles Personal assistant, Sprint manager Expect Hard problems"},
				{two, "Runs on Claude Code · Opus Our record Accepted the first time: not known yet."},
				{below, "Take care After two failures, a higher level takes over. The level is an estimate. Not measured yet."},
				{below, "Below the usual level for a manager (L4)"},
				{outside, "Steward · Level not known"},
				{label, "Personal assistant, level L5 estimate. About Moss"},
				{expanded, "true"},
				{colour, map[string]string{"light": "rgb(124, 58, 237)", "dark": "rgb(196, 181, 253)"}[theme]},
			} {
				if !strings.Contains(c.got, c.want) || strings.Contains(c.got, "CUT OFF") {
					t.Errorf("%s: %q lacks %q", name, c.got, c.want)
				}
			}
			if closed != "" {
				t.Errorf("%s: Escape leaves the card open", name)
			}
		}
	}
	// The keyboard opens the card too. The page reads its list again every few
	// seconds; a card in use stays and follows the new badge.
	var byKey, left, stays, again string
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(1280, 900), chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="chain"]`, chromedp.ByQuery), chromedp.WaitVisible("#team-chain-rows button.agent-badge", chromedp.ByQuery),
		chromedp.Evaluate(`document.querySelector('`+badgeOf("assistant")+`').focus({focusVisible: true})`, nil), chromedp.Evaluate(card, &byKey),
		chromedp.KeyEvent(kb.Tab), chromedp.Sleep(50*time.Millisecond), chromedp.Evaluate(card, &left),
		chromedp.Click(badgeOf("conductor:28"), chromedp.ByQuery),
		// The same agent stands in a second row, and what is known of it changed, its role too.
		chromedp.Evaluate(`(() => { for (const b of document.querySelectorAll('#team-chain-rows button.agent-badge')) { const mine = b.getAttribute('aria-expanded') === 'true', n = bashyBoard.agentBadge(mine ? {...b.agent, role: 'steward', expect: 'Changed since'} : b.agent); if (mine) { const other = bashyBoard.agentBadge({...b.agent, expect: 'Another row'}); const row = document.createElement('div'); row.dataset.key = 'another'; row.append(other); document.querySelector('#team-chain-rows').prepend(row); } b.replaceWith(n); } })()`, nil),
		chromedp.Sleep(50*time.Millisecond), chromedp.Evaluate(card, &stays),
		chromedp.Evaluate(`String([...document.querySelectorAll('button.agent-badge[aria-expanded=true]')].map(n => n.agent.expect))`, &again)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(byKey, "Top level") || strings.Contains(left, "Top level") || !strings.Contains(stays, "Lark") || !strings.Contains(stays, "Changed since") || again != "Changed since" {
		t.Errorf("by keyboard %q, after Tab %q, after the list was read again %q (%s)", byKey, left, stays, again)
	}
	assertNoJSErrors(t, "agent badge", errs())
}

// The chat list and the head of the open chat, and the sprint card with its
// manager, use the same part.
func TestAgentBadgeInChat(t *testing.T) {
	base, ctx, _ := todayDOMEnv(t, "<p>Feed</p>", func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				json.NewEncoder(w).Encode(map[string]any{"members": []any{map[string]any{"agent_key": "wren", "name": "wren", "nick": "Wren", "badge": team.NewBadge(badgeLabels["wren"])}}})
			case "/api/today/chat/messages":
				json.NewEncoder(w).Encode(map[string]any{"can_start": true, "messages": []any{}, "seats": []any{
					map[string]any{"id": "assistant", "agent_key": "moss", "name": "Moss", "nick": "Moss", "label": badgeLabels["moss"].Text(), "live": true, "badge": team.NewBadge(badgeLabels["moss"], "assistant")},
					map[string]any{"id": "manager:27", "agent_key": "lark", "name": "Lark", "nick": "Lark", "label": badgeLabels["lark"].Text(), "live": true, "badge": team.NewBadge(badgeLabels["lark"], "manager")},
					// A manually added member has a badge but no known app/model (about is omitted).
					map[string]any{"id": "unknown", "agent_key": "finch", "name": "Finch", "nick": "Finch", "live": true, "badge": team.NewBadge(fleet.AgentLabel{Nick: "Finch"})},
				}})
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	const heads = `[...document.querySelectorAll('#today-chat-to .agent-badge')].map(n => n.dataset.role + ' ' + n.querySelector('.ab-level').innerText.replace(/\s+/g, ' ')).join()`
	for _, width := range []int64{1280, 390} {
		for _, theme := range []string{"light", "dark"} {
			name := fmt.Sprintf("%d-%s", width, theme)
			var rows, first, second, card, unknown string
			var beside, nested, oneLine bool
			if err := chromedp.Run(ctx, themed(theme), chromedp.EmulateViewport(width, 900), chromedp.Navigate(base+"/today/")); err != nil {
				t.Fatal(err)
			}
			useChat(t, ctx, chromedp.WaitVisible("#today-chat-to button.agent-badge", chromedp.ByQuery), chromedp.Evaluate(heads, &first),
				chromedp.Evaluate(`(() => { const a = document.querySelector('#today-chat-agent').getBoundingClientRect(), b = document.querySelector('#today-chat-to .agent-badge').getBoundingClientRect(); return b.top < a.bottom && b.right <= innerWidth; })()`, &beside),
				chromedp.Click("#today-chat-to button.agent-badge", chromedp.ByQuery), chromedp.Evaluate(`document.querySelector('#agent-card').innerText`, &card), badgeShot("chat-"+name),
				chromedp.Click("#today-chat-agent", chromedp.ByQuery), chromedp.WaitVisible("#today-chat-people .agent-badge", chromedp.ByQuery), badgeShot("chat-list-"+name),
				chromedp.Evaluate(`[...document.querySelectorAll('#today-chat-people .tc-agent')].map(n => n.innerText.replace(/\s+/g, ' ')).join('\n')`, &rows),
				chromedp.Evaluate(`!!document.querySelector('button button')`, &nested),
				chromedp.Evaluate(`[...document.querySelectorAll('#today-chat-people .agent-badge')].every(n => n.offsetHeight < 32)`, &oneLine),
				clickChat("Lark"), chromedp.Poll(heads+`.startsWith('manager')`, nil), chromedp.Evaluate(heads, &second),
				chromedp.Click("#today-chat-agent", chromedp.ByQuery), clickChat("Finch"),
				chromedp.Poll(`document.querySelector("#today-chat-to .tc-label strong")?.textContent === "Finch"`, nil),
				chromedp.Evaluate(`document.querySelector("#today-chat-to .tc-label > span").textContent`, &unknown))
			if strings.Contains(rows, "undefined") || unknown != "" {
				t.Errorf("%s: unknown member label leaked metadata: rows %q, header suffix %q", name, rows, unknown)
			}
			for _, want := range []string{"Claude Code · Opus Personal assistant L5 estimate", "Claude Code · Sonnet Sprint manager L3 estimate", "Wren", "L2 estimate"} {
				if !strings.Contains(rows, want) {
					t.Errorf("%s: the list lacks %q:\n%s", name, want, rows)
				}
			}
			if !strings.HasPrefix(first, "assistant L5") || !strings.HasPrefix(second, "manager L3") || !beside || nested || !oneLine || !strings.Contains(card, "Hard problems, security, advice.") {
				t.Errorf("%s: head %q then %q, beside the name %t, a button in a button %t, one line %t, card %q", name, first, second, beside, nested, oneLine, card)
			}
		}
	}
}

func TestAgentBadgeOnSprintPage(t *testing.T) {
	stubBoardWith(t, func() *board.Board {
		return &board.Board{SchemaVersion: board.SchemaVersion, Role: "steward", Scope: "machine-global", Title: "Board", GeneratedAt: time.Now().UTC(),
			Sprints: []board.Sprint{{ID: 28, Title: "Plan the garden", Column: "doing", Manager: "lark", ManagerLabel: badgeLabels["lark"].Text(), ManagerBadge: team.NewBadge(badgeLabels["lark"], "manager")}},
			Panels: []board.PanelView{{ID: "sessions", Title: "Sessions", Columns: []string{"id", "tool", "model", "band", "role"},
				Rows: [][]string{{"reed-1", "codex", "raw-astra", "4", "manager"}}, Badges: []*team.Badge{team.NewBadge(badgeLabels["reed"], "manager")}}},
		}
	})
	base, ctx, errs := domEnvWrapped(t, Options{}, nil)
	for _, width := range []int64{1280, 390} {
		for _, theme := range []string{"light", "dark"} {
			name := fmt.Sprintf("%d-%s", width, theme)
			var manager, session, card string
			if err := chromedp.Run(ctx, themed(theme), chromedp.EmulateViewport(width, 900), chromedp.Navigate(base+"/sprint/"),
				chromedp.WaitVisible(".manager button.agent-badge", chromedp.ByQuery), chromedp.Evaluate(`document.querySelector('.manager').innerText.replace(/\s+/g, ' ')`, &manager),
				chromedp.WaitReady("bashy-agents .agent-badge", chromedp.ByQuery), chromedp.Evaluate(`document.querySelector('bashy-agents [data-session]').textContent`, &session),
				chromedp.Click(".manager button.agent-badge", chromedp.ByQuery), chromedp.Evaluate(`document.querySelector('#agent-card').innerText`, &card), badgeShot("sprint-"+name)); err != nil {
				t.Fatal(name, err)
			}
			if !strings.Contains(manager, "Lark · Claude Code · Sonnet Sprint manager L3 estimate") || !strings.Contains(session, "Codex · AstraSprint managerL4measured") || !strings.Contains(card, "Below the usual level") {
				t.Errorf("%s: manager %q, session %q, card %q", name, manager, session, card)
			}
		}
	}
	assertNoJSErrors(t, "agent badge", errs())
}
