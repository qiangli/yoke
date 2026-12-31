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
	const data = `{"chain":[{"role":"owner","kind":"owner","name":"You"},{"role":"conductor:27","kind":"manager","member":"moss","name":"Moss","sprint":27,"reports_to":"owner"},{"role":"conductor:31","kind":"manager","member":"moss","name":"Moss","sprint":31,"reports_to":"owner"}],"members":[{"name":"moss","nick":"Moss","agent_key":"moss","working":true,"state":"working","sprint":27,"sessions":2},{"name":"moss","nick":"Moss","agent_key":"moss","working":true,"state":"working","sessions":1}]}`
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
		if !strings.Contains(memberText, "Sprint #"+label) || !strings.Contains(roleText, "Sprint "+label) {
			t.Errorf("missing sprint %s; members %q; organization %q", label, memberText, roleText)
		}
	}
	assertNoJSErrors(t, "team rows", errs())
}
