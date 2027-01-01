//go:build verifydom

package webconsole

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/atlas"
)

func TestTeamPauseBrowser(t *testing.T) {
	var sent atomic.Value
	base, ctx, errs := domEnvWrapped(t, Options{Panels: []Panel{{Name: "team", Label: "Team", Path: "/team/", Available: true, Views: []string{atlas.WebViewBeside}}}}, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/team":
				if sent.Load() != nil {
					io.WriteString(w, `{"members":[{"name":"alpha","nick":"Gita","working":true,"actions":["resume"],"progress":"Paused"}]}`)
					return
				}
				io.WriteString(w, `{"members":[{"name":"alpha","nick":"Gita","working":true,"actions":["pause"],"groups":{"pause":{"name":"alpha","action":"pause","names":["beta","alpha"],"question":"Pause Gita and the team: Quill?"}}}]}`)
			case "/api/team/action":
				b, _ := io.ReadAll(r.Body)
				sent.Store(string(b))
				w.WriteHeader(202)
				io.WriteString(w, `{"ok":true}`)
			default:
				next.ServeHTTP(w, r)
			}
		})
	})
	if e := chromedp.Run(ctx, chromedp.Navigate(base+"/team/"), chromedp.Click(`[data-view="members"]`, chromedp.ByQuery),
		chromedp.Poll(`[...document.querySelectorAll("button")].some(b=>b.textContent=="Pause with team")`, nil, chromedp.WithPollingTimeout(4*time.Second)),
		chromedp.Evaluate(`[...document.querySelectorAll("button")].find(b=>b.textContent=="Pause with team").click()`, nil),
		chromedp.Poll(`document.querySelector("#team-confirm-text").textContent=="Pause Gita and the team: Quill?"`, nil)); e != nil {
		t.Fatal(e, errs())
	}
	if sent.Load() != nil {
		t.Fatal("ran before yes")
	}
	if e := chromedp.Run(ctx, chromedp.Click("#team-confirm-yes", chromedp.ByQuery), chromedp.Poll(`document.body.innerText.includes("Paused")&&document.body.innerText.includes("Resume")`, nil, chromedp.WithPollingTimeout(4*time.Second))); e != nil {
		t.Fatal(e, errs())
	}
	if got := sent.Load().(string); !strings.Contains(got, `"names":["beta","alpha"]`) {
		t.Fatal(got)
	}
}
