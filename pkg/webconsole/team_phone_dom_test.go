//go:build verifydom

package webconsole

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/room"
)

func teamPhoneCookie(t *testing.T, s *server, apps ...string) *http.Cookie {
	t.Helper()
	if s.pairing == nil {
		s.pairing = newPairStore(filepath.Join(t.TempDir(), "pairing.json"))
	}
	_, secret, err := s.pairing.issueTicket(apps, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.pairing.redeem(secret, "test phone", "browser")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.sessions.Mint(deviceSubject(currentOSUser(), d.ID))
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: token}
}

func TestTeamPhoneChoices(t *testing.T) {
	for _, tc := range []struct {
		path, button string
		want         bool
	}{{"/", "#settings-btn", false}, {"/today/", "#today-phone", true}} {
		t.Run(tc.button, func(t *testing.T) {
			f, run := phoneBrowser(t)
			var cat struct{ Apps []Status }
			if err := json.Unmarshal([]byte(f.request("GET", f.local.URL+"/api/apps?catalog=1", "", "", "", f.owner, 200)), &cat); err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, a := range cat.Apps {
				if a.Name != "team" {
					continue
				}
				count++
				if a.Source != "builtin" || a.Path != "/team/" || a.Label != "Team" || a.Icon == "" || a.Tip == "" || a.Status != "ready" {
					t.Fatal("incomplete Team tile")
				}
			}
			if count != 1 {
				t.Errorf("got %d Team tiles", count)
			}
			run(network.SetCookie(sessionCookie, f.owner.Value).WithURL(f.local.URL+"/"), chromedp.Navigate(f.local.URL+tc.path), phoneClick(tc.button), chromedp.WaitVisible("#phone-allow", chromedp.ByQuery))
			var choices []bool
			run(chromedp.Evaluate(`Array.from(document.querySelectorAll(".pair-scope-box[value=team]"),box=>box.checked)`, &choices))
			if !slices.Equal(choices, []bool{tc.want}) {
				t.Fatalf("Team choices %v want [%t]", choices, tc.want)
			}
			run(phoneClick("#phone-allow"), chromedp.WaitVisible(".pair-qr", chromedp.ByQuery))
			issued := f.s.pairing.mustLoad(t).Tickets
			if len(issued) != 1 || slices.Contains(issued[0].Scope, "team") != tc.want || slices.Contains(defaultDeviceScope, "team") {
				t.Fatal("wrong Team permission")
			}
		})
	}
}

func TestTeamPhoneRead(t *testing.T) {
	h, s, owner, p := setupTeamTestEnv(t)
	if _, err := p.Bind(t.Context(), "yara-tm"); err != nil {
		t.Fatal(err)
	}
	sess, err := p.Lease(t.Context(), agentpool.Request{Member: "yara-tm", Role: "worker", Repo: t.TempDir(), Task: "Draft update Sprint 27 todo 123"})
	if err != nil {
		t.Fatal(err)
	}
	card := room.Card{ID: sess.ID, Member: "yara-tm", Tool: "claude", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	if err := room.SetTurn(card, &room.TurnStop{State: "limit", Reason: "Usage limit reached", Since: time.Now().UTC().Add(-time.Minute), Reset: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, c := phoneTeamWriteCookie(t, s, "team")

	for _, path := range []string{"/team/", "/team.js", "/api/team"} {
		w := teamReq(h, "GET", path, "localhost", "", "", c, false)
		if w.Code != 200 {
			t.Errorf("%s returned %d", path, w.Code)
		}
		if path == "/api/team" {
			for _, key := range []string{"Yara", "Claude", "limit", "stop_reset", `"state":"stopped"`, `"sprint":27`, `"since":`} {
				if !strings.Contains(w.Body.String(), key) {
					t.Errorf("missing %s", key)
				}
			}
			if strings.Contains(w.Body.String(), "silas-tm") || strings.Contains(w.Body.String(), "Draft update") || strings.Contains(w.Body.String(), `"todo":`) || strings.Contains(w.Body.String(), `"window":`) {
				t.Error("phone exposed addable members")
			}
		}
	}
	for _, bad := range []struct {
		host, origin string
		relay        bool
	}{{"foreign.invalid", "", false}, {"localhost", "http://foreign.invalid", false}, {"localhost", "", true}} {
		if w := teamReq(h, "GET", "/api/team", bad.host, bad.origin, "", c, bad.relay); w.Code != 403 {
			t.Errorf("untrusted request returned %d", w.Code)
		}
	}
	for _, path := range []string{"/api/team/add", "/api/team/stop", "/api/team/remove", "/api/shape/team/edit", "/api/team"} {
		if w := teamReq(h, "POST", path, "localhost", "http://localhost", `{"name":"yara-tm"}`, c, false); w.Code != 403 {
			t.Errorf("%s got %d", path, w.Code)
		}
	}
	if t.Failed() {
		return
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	a, done := chromedp.NewExecAllocator(context.Background(), browserOpts()...)
	defer done()
	ctx, cancel := chromedp.NewContext(a)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 16*time.Second)
	defer stop()
	for _, who := range []*http.Cookie{c, owner} {
		var ok bool
		expr := `!!document.querySelector("#team-add-btn").offsetWidth && !!document.querySelector(".tm-actions button")`
		if who == c {
			expr = `document.body.innerText.includes("Make a new code with Team checked") && document.body.innerText.includes("limit") && !document.querySelector("#team-add-btn")?.offsetWidth && !document.querySelector(".tm-actions button,#team-nav a[href='today/'],#team-nav a[href='sprint/']")`
		}
		if err := chromedp.Run(ctx, network.SetCookie(sessionCookie, who.Value).WithURL(srv.URL+"/"), chromedp.Navigate(srv.URL+"/team/"), chromedp.WaitVisible(".tm-card", chromedp.ByQuery), chromedp.Evaluate(expr, &ok)); err != nil || !ok {
			t.Fatalf("wrong Team controls (owner %v): %v", who == owner, err)
		}
	}
}

func TestTeamPhoneLinks(t *testing.T) {
	f, run := phoneBrowser(t)
	host := net.JoinHostPort("desk.local", strconv.Itoa(f.p.port))
	for _, team := range []bool{false, true} {
		apps := []string{"today"}
		if team {
			apps = append(apps, "team")
		}
		c := teamPhoneCookie(t, f.s, apps...)
		if !team {
			// A stored label from before Team was a panel must not grant it.
			if err := f.s.pairing.mutate(func(st *pairState) error { st.Devices[0].Scope = append(st.Devices[0].Scope, "team"); return nil }); err != nil {
				t.Fatal(err)
			}
			f.allow(200)
		}
		wantCode := 403
		if team {
			wantCode = 200
		}
		f.request("GET", f.lan+"/api/team", "", "", host, c, wantCode)
		for _, suffix := range []string{"", "?catalog=1"} {
			var catalog struct{ Apps []Status }
			if err := json.Unmarshal([]byte(f.request("GET", f.local.URL+"/api/apps"+suffix, "", "", "", c, 200)), &catalog); err != nil {
				t.Fatal(err)
			}
			if len(catalog.Apps) != len(apps) {
				t.Errorf("wanted only %v, got %d tiles", apps, len(catalog.Apps))
			}
			for _, a := range catalog.Apps {
				if !slices.Contains(apps, a.Name) || a.LaunchPath != "" && a.LaunchPath != a.Path {
					t.Errorf("unexpected phone link %q %q", a.Name, a.LaunchPath)
				}
			}
		}
		if doc := f.request("GET", f.lan+"/sprint/", "", "", host, c, 403); strings.Contains(doc, "--allow") || !strings.Contains(doc, "Back to Brief") {
			t.Error("missing phone guidance")
		}
		if !team {
			doc := f.request("GET", f.local.URL+"/team/", "", "", "", c, 403)
			if !strings.Contains(doc, "This phone may not open Team. Make a new code on your computer and tick Team under More choices.") || !strings.Contains(doc, `href="/today/"`) || strings.Contains(doc, "bashy app") {
				t.Error("missing phone refusal page")
			}
			f.request("GET", f.local.URL+"/api/team", "", "", "", c, 403)
		}
		var tiles []string
		run(network.SetCookie(sessionCookie, c.Value).WithURL(f.local.URL+"/"), chromedp.Navigate(f.local.URL+"/"), chromedp.WaitVisible(".tile[data-app=today]", chromedp.ByQuery), chromedp.Evaluate(`Array.from(new Set(Array.from(document.querySelectorAll("a.tile"),a=>a.pathname))).sort()`, &tiles))
		expected := []string{"/today/"}
		if team {
			expected = []string{"/team/", "/today/"}
		}
		if !slices.Equal(tiles, expected) {
			t.Errorf("launcher links %v want %v", tiles, expected)
		}
		var links []string
		run(chromedp.Navigate(f.local.URL+"/today/"), chromedp.WaitReady("#today-chat-card", chromedp.ByQuery), chromedp.Poll(`!!window.todayPages`, nil), chromedp.Evaluate(`window.todayPages.then(()=>{window.linksReady=true});void 0`, nil), chromedp.Poll("!!window.linksReady", nil), chromedp.Evaluate(`Array.from(document.querySelectorAll("#today-nav a,#today-chat-card a"),a=>a.pathname)`, &links))
		want := []string{"/today/"}
		if team {
			want = append(want, "/team/")
		}
		if !slices.Equal(links, want) {
			t.Errorf("phone links %v want %v", links, want)
		}
	}
}
