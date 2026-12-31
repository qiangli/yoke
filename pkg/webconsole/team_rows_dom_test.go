//go:build verifydom

package webconsole

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestTeamOneRowPerAgent(t *testing.T) {
	const data = `{"chain":[{"role":"owner","kind":"owner","name":"You"},{"role":"conductor:27","kind":"manager","member":"moss","name":"Moss","sprint":27,"reports_to":"owner"},{"role":"conductor:31","kind":"manager","member":"moss","name":"Moss","sprint":31,"reports_to":"owner"}],"members":[{"name":"moss","nick":"Moss","agent_key":"moss","working":true,"state":"working","sprint":27,"sessions":2}]}`
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" {
				io.WriteString(w, data)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	var members, roles int
	var memberText, roleText string
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"), chromedp.WaitReady("#team-list .tm-card", chromedp.ByQuery), chromedp.Evaluate(`document.querySelectorAll('#team-list .tm-card[data-member="moss"]').length`, &members), chromedp.Evaluate(`document.querySelector('#team-list').innerText`, &memberText), chromedp.Evaluate(`[...document.querySelectorAll('#team-chain-rows > li')].filter(e=>e.textContent.includes('Moss')).length`, &roles), chromedp.Evaluate(`document.querySelector('#team-chain-rows').innerText`, &roleText)); err != nil {
		t.Fatal(err)
	}
	if members != 1 || roles != 1 {
		t.Fatalf("members=%d roles=%d; members %q; organization %q", members, roles, memberText, roleText)
	}
	for _, label := range []string{"27", "31"} {
		if !strings.Contains(roleText, "Sprint "+label) {
			t.Errorf("missing sprint %s; members %q; organization %q", label, memberText, roleText)
		}
	}
	assertNoJSErrors(t, "team rows", errs())
}

func TestTeamDuplicateSessionsMembers(t *testing.T) {
	const data = `{"chain":[{"role":"owner","kind":"owner","name":"You"},{"role":"boss","kind":"assistant","member":"reed","name":"Reed","reports_to":"owner"},{"role":"w27","kind":"worker","member":"moss","name":"Moss","sprint":27,"task":"Long task","reports_to":"owner","running":true},{"role":"w31","kind":"worker","member":"moss","name":"Moss","sprint":31,"task":"Short task","reports_to":"boss","running":true}],"members":[{"name":"moss","nick":"Moss","agent_key":"moss","working":true,"state":"working","one_shot":true,"starter":"You","reports_to":"boss","window":"short","sprint":31,"task":"Short task","since":"2026-12-30T10:00:00Z"},{"name":"moss","nick":"Moss","agent_key":"moss","working":true,"state":"working","window":"long","sprint":27,"task":"Long task","since":"2026-12-30T09:00:00Z"}]}`
	base, ctx, errs := domEnvWrapped(t, Options{}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" {
				io.WriteString(w, data)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	var count int
	var text, chat string
	if err := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"), chromedp.WaitReady("#team-list .tm-card", chromedp.ByQuery), chromedp.Evaluate(`document.querySelectorAll('#team-list .tm-card[data-member="moss"]').length`, &count), chromedp.Evaluate(`document.querySelector('#team-list').innerText`, &text), chromedp.Evaluate(`document.querySelector('#team-chain-rows .tm-chat').href`, &chat)); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("cards = %d, want 1: %q", count, text)
	}
	for _, s := range []string{"2 sessions", "Long task", "Short task", "Worker on Sprint 27: Long task · Reports to You", "Worker on Sprint 31: Short task · Reports to Reed"} {
		if !strings.Contains(text, s) {
			t.Errorf("missing %q in %q", s, text)
		}
	}
	if strings.Index(text, "Long task") > strings.Index(text, "Short task") {
		t.Errorf("longest session should appear first: %q", text)
	}
	if !strings.Contains(chat, "window%3Along") {
		t.Errorf("chat target = %q, want interactive window", chat)
	}
	assertNoJSErrors(t, "duplicate sessions", errs())
}
