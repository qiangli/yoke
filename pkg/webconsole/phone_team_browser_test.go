//go:build verifydom

package webconsole

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/atlas"
)

func managedTestPhone(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), phoneConnKey{}, &phoneConn{})))
	})
}

func TestPhoneTeamLifecycle(t *testing.T) {
	h, s, owner, _, _ := phoneWorkBoard(t)
	choices := readWorkChoices(t, h, owner)
	phone := managedTestPhone(h)
	allowTestPhone(t, s)
	fresh := teamPhoneCookie(t, s, "team", "today")
	restricted := teamPhoneCookie(t, s, "today")
	oldRead := teamPhoneCookie(t, s, "team", "today.chat.read")
	request := func(c *http.Cookie, path, body string, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://localhost")
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(c)
		w := httptest.NewRecorder()
		phone.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d want %d: %.180s", path, w.Code, want, w.Body.String())
		}
	}
	name := `{"name":"silas-tm"}`
	start := `{"name":"silas-tm","sprint":"` + choices[0].ID + `","task":"Water plants","request_id":"water"}`
	actions := []struct {
		path, body string
		want       int
	}{
		{"/api/team/add", name, 200}, {"/api/today/chat/session", start, 201}, {"/api/team/stop", name, 200}, {"/api/team/remove", name, 200},
	}
	for _, act := range actions {
		request(restricted, act.path, act.body, 403)
	}
	request(oldRead, actions[1].path, start, 403)
	for _, act := range actions {
		request(fresh, act.path, act.body, act.want)
		if act.want == 201 {
			request(fresh, act.path, act.body, act.want)
		}
	}
	if _, err := s.pairing.revokeAll(); err != nil {
		t.Fatal(err)
	}
	for _, act := range actions {
		request(fresh, act.path, act.body, 403)
	}
}

func TestPhoneTeamBrowser(t *testing.T) {
	phoneWorkBoard(t)
	feed := newFakeTodayFeed(t, "<p>Ready</p>")
	s, h, closer, err := newHandler(Options{Ctx: t.Context(), Panels: append(Discover(), Panel{Name: "today", Label: "Today", Path: "/today/", Mode: atlas.WebProxy, Port: feed.port, Available: true})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closer() })
	s.requireLogin = false
	s.initLoginSessions()
	allowTestPhone(t, s)
	c := teamPhoneCookie(t, s, "today", "team")
	server := httptest.NewServer(managedTestPhone(h))
	defer server.Close()
	opts := browserOpts()
	// The sprint fixture nests TMPDIR inside the test home. Chrome needs a
	// short Unix socket path even when the judge supplies a long home.
	if runtime.GOOS == "linux" {
		dir, err := os.MkdirTemp("/tmp", "phone-")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		opts = append(opts, chromedp.Env("TMPDIR="+dir))
	}
	a, done := chromedp.NewExecAllocator(context.Background(), opts...)
	defer done()
	ctx, cancel := chromedp.NewContext(a)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 40*time.Second)
	defer stop()
	if err := chromedp.Run(ctx); err != nil {
		t.Fatal(err)
	}
	team := chromedp.Navigate(server.URL + "/team/")
	fits := chromedp.Poll("document.documentElement.scrollWidth<=390", nil)
	useChat(t, ctx, chromedp.EmulateViewport(390, 844), network.SetCookie(sessionCookie, c.Value).WithURL(server.URL+"/"), team, seeChat("Yara"), seeChat("stay on"), fits,
		phoneClick("#team-add-btn"), phoneClick("#team-picker [data-member=silas-tm] .tm-btn"), phoneClick("#team-confirm-yes"), chromedp.Poll(`Array.from(document.querySelectorAll(".tm-card")).some(c=>c.querySelector(".tm-actions")&&c.innerText.includes("Silas"))`, nil))
	useChat(t, ctx, chromedp.Navigate(server.URL+"/today/"), seeChat("Start and send"), phoneClick("#today-chat-agent"), chromedp.Click(`//*[@id="today-chat-people"]//button[contains(.,"Silas")]`, chromedp.BySearch), phoneClick("#today-chat-sprint"), seeChat("Orchard"), seeChat("No sprint"), fits,
		chromedp.Poll(`!document.querySelector("select[aria-label=Folder]")&&!document.body.innerText.includes("May work without")`, nil),
		clickChat("Orchard"), typeChat("Water plants"), phoneClick("#today-chat-send"))
	useChat(t, ctx, chromedp.Poll(`performance.getEntriesByType("resource").some(r=>r.name.endsWith('/api/today/chat/session')&&r.responseStatus===201)`, nil))
	useChat(t, ctx, team, phoneClick(`[data-view="members"]`), clickChat("Stop"), seeChat("Stop Silas on Sprint 6?"), fits, phoneClick("#team-confirm-yes"), chromedp.Poll(`!Array.from(document.querySelectorAll(".tm-actions button")).some(b=>b.innerText==="Stop")`, nil))
	useChat(t, ctx, chromedp.Click(`//*[contains(@class,'tm-card') and contains(.,'Silas')]//button[.='Remove']`, chromedp.BySearch), phoneClick("#team-confirm-yes"), chromedp.Poll(`!document.body.innerText.includes("Silas")`, nil))
	pool, err := teamPoolOpen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Lease(t.Context(), agentpool.Request{Member: "yara-tm", Repo: t.TempDir(), Role: "worker", Task: "Check Sprint 99"}); err != nil {
		t.Fatal(err)
	}
	useChat(t, ctx, team, phoneClick(`[data-view="members"]`), clickChat("Stop"), seeChat("Stop Yara?"), phoneClick("#team-confirm-cancel"))
	_, old := phoneTeamWriteCookie(t, s, "team", "today")
	useChat(t, ctx, network.SetCookie(sessionCookie, old.Value).WithURL(server.URL+"/"), team, seeChat("Make a new code with Team checked"), fits, chromedp.Poll(`!document.querySelector('#team-add-btn').offsetWidth&&!document.querySelector('.tm-actions button')`, nil))
}

func TestPhoneTeamConsent(t *testing.T) {
	t.Run("command", func(t *testing.T) {
		port := pairTestPort(t)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("BASHY_HOME", t.TempDir())
		for _, machine := range []bool{false, true} {
			var out bytes.Buffer
			if err := runPair(t.Context(), &out, pairOptions{TTL: time.Hour, Window: time.Minute, Allow: []string{"team"}, Host: "127.0.0.1", Port: port, NoWait: true, NoQR: true, JSON: machine}); err != nil {
				t.Fatal(err)
			}
			if machine {
				var result pairEnvelope
				if json.Unmarshal(out.Bytes(), &result) != nil || strings.Join(result.Scope, ",") != "team,team:write" {
					t.Fatal("invalid CLI JSON or Team scope")
				}
			} else if !strings.Contains(out.String(), "This phone can read, write to, add, start and stop your agents.") {
				t.Fatal("missing CLI consent line")
			}
		}
	})
	for _, fromToday := range []bool{true, false} {
		f, run := phoneBrowser(t)
		path, selector := "/", "#settings-btn"
		if fromToday {
			path, selector = "/today/", "#today-phone"
		}
		run(network.SetCookie(sessionCookie, f.owner.Value).WithURL(f.local.URL+"/"), chromedp.Navigate(f.local.URL+path), phoneClick(selector), chromedp.WaitVisible("#phone-allow", chromedp.ByQuery))
		if !fromToday {
			run(chromedp.Evaluate(`document.querySelector(".pair-scope-box[value=team]").click()`, nil))
		}
		run(phoneClick("#phone-allow"), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery), seeChat("This phone can read, write to, add, start and stop your agents."))
		b, _ := json.Marshal(f.s.pairing.mustLoad(t).Tickets)
		if !strings.Contains(string(b), "team:write") {
			t.Fatal("missing write grant")
		}
	}
}
