// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"testing"

	"github.com/chromedp/chromedp"
)

// A-166: a member has one state, the same word in the chain and in the list;
// who works stands first, and the count at the top agrees. Only work the team
// started has a button to end it. A holder outside the team who is not seen
// running has no mark: nobody here knows whether it is free.
func TestTeamPageStates(t *testing.T) {
	const body = `{"can_manage":true,"chain":[
{"role":"owner","kind":"owner","name":"You","running":true},
{"role":"assistant","kind":"assistant","member":"mira","reports_to":"owner","name":"Mira","running":true},
{"role":"m12","kind":"manager","member":"pavel","reports_to":"assistant","sprint":12,"name":"Pavel","running":true},
{"role":"w1","kind":"worker","member":"jonas","reports_to":"m12","sprint":12,"task":"Compare the prices of three nurseries and write a short list","name":"Jonas","running":true},
{"role":"m13","kind":"manager","reports_to":"assistant","sprint":13,"name":"An agent outside your team","running":false}],
"members":[
{"name":"otto","nick":"Otto-with-a-name-that-is-longer-than-the-phone-is-wide","app":"Claude Code"},
{"name":"runa","nick":"Runa","stop_state":"limit"},
{"name":"pavel","nick":"Pavel","working":true,"stop_state":"error","stop_reason":"it lost the connection to the computer where the work was going on"},
{"name":"mira","nick":"Mira"},
{"name":"jonas","nick":"Jonas","working":true,"task":"Draw the paths"}]}`
	base, ctx, _ := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	var cards, chain, count, end string
	var cut int
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/team/"),
		chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.WaitVisible(".tm-card", chromedp.ByQuery),
		chromedp.Evaluate(`[...document.querySelectorAll('#team-list .tm-card')].map(c => c.dataset.member + '=' + c.querySelector('.tm-badge span:last-child').textContent).join(', ')`, &cards),
		chromedp.Evaluate(`[...document.querySelectorAll('#team-chain-rows .tm-row')].map(r => r.querySelector('.tm-name').textContent + '=' + (r.querySelector('.tm-badge span:last-child')?.textContent || 'no mark')).join(', ')`, &chain),
		chromedp.Evaluate(`[...document.querySelectorAll('#team-count .tm-badge span:last-child')].map(e => e.textContent).join(', ')`, &count),
		chromedp.Evaluate(`[...document.querySelectorAll('.tm-state, .tm-name, .tm-role')].filter(e => e.scrollWidth > e.clientWidth).length`, &cut),
		chromedp.Evaluate(`[...document.querySelectorAll('.tm-card')].filter(c => /End the work|Stop$/m.test(c.querySelector('.tm-actions').innerText)).map(c => c.dataset.member).join(', ')`, &end),
	); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ what, got, want string }{
		{"list", cards, "jonas=Working, pavel=Stopped, runa=Limit reached, mira=Idle, otto=Free"},
		{"chain", chain, "You=no mark, Mira=Idle, Pavel=Stopped, Jonas=Working, An agent outside your team=no mark"},
		{"count", count, "1 working, 1 stopped, 1 limit reached, 1 idle, 1 free"},
		{"members whose work can be ended", end, "jonas, pavel"},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.what, c.got, c.want)
		}
	}
	if cut != 0 {
		t.Errorf("%d names, roles or state lines are cut off on a phone", cut)
	}
}
