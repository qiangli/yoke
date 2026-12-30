// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

//go:build verifydom

package webconsole

import (
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

// Sign in on the Team page beside the chat opens the sign-in page itself, not
// in the frame, where a browser refuses it. Today then has Team beside again.
func TestTodaySignInFromPageBesideChat(t *testing.T) {
	feed := newFakeTodayFeed(t, "<p>Feed</p>")
	base, ctx, _ := domEnvWrapped(t, Options{Panels: []Panel{
		{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true},
		{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}},
	}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/team" { // as for a browser that is not signed in
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"sign_in_required":true}`))
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	wait := func(js string) chromedp.Action {
		return chromedp.Poll(js, nil, chromedp.WithPollingInterval(50*time.Millisecond), chromedp.WithPollingTimeout(8*time.Second))
	}
	const inTeam = `document.querySelector('#today-app-frame')?.contentDocument?.querySelector('#team-signin')`
	for _, step := range []struct {
		name string
		do   chromedp.Action
	}{
		{"Team beside the chat", chromedp.Tasks{chromedp.EmulateViewport(1440, 900), chromedp.Navigate(base + "/today/"),
			chromedp.WaitVisible(`.tc-edge`, chromedp.ByQuery), // the chat's script now handles the links
			chromedp.Click(`#today-nav a[href="team/"]`, chromedp.ByQuery), wait(inTeam + `?.getClientRects().length>0&&document.querySelector('#today-app-frame').style.visibility===''`)}},
		{"sign in", chromedp.Tasks{chromedp.Evaluate(inTeam+`.click()`, nil),
			chromedp.WaitReady(`input[name=next][value="/today/"]`, chromedp.ByQuery)}},
		{"back on Today", chromedp.Tasks{chromedp.Navigate(base + "/today/"), wait(`document.querySelector('#today-app-frame')?.contentDocument?.location.pathname==='/team/'`)}},
	} {
		if err := chromedp.Run(ctx, step.do); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}
}
