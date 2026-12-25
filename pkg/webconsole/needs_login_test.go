package webconsole

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/coopauth"
)

func needsTestConsole(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	isolateNeedsStore(t)
	s, h, closeServer, err := newHandler(Options{Ctx: t.Context(), Auth: okAuth{password: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeServer() })
	s.boards.board, s.boards.at = fakeBoard(t), time.Now()
	return h
}

func needsSignIn(t *testing.T, h http.Handler, next string) *http.Response {
	t.Helper()
	v := url.Values{"user": {currentOSUser()}, "password": {"fixture"}, "next": {next}}
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("login status %d", w.Code)
	}
	return w.Result()
}

func needsRoundTrip(t *testing.T, h http.Handler, other *http.Cookie) *http.Cookie {
	t.Helper()
	page := do(h, "GET", "/login?next="+url.QueryEscape(needsReturn), "127.0.0.1:1", nil)
	if !strings.Contains(page.Body.String(), `name="next" value="`+needsReturn+`"`) {
		t.Fatal("missing return destination")
	}
	resp := needsSignIn(t, h, needsReturn)
	if resp.Header.Get("Location") != needsReturn || len(resp.Cookies()) != 1 {
		t.Fatal("login did not return to the board with a session")
	}
	cookie := resp.Cookies()[0]
	headers := http.Header{"Cookie": {cookie.String()}}
	if page := do(h, "GET", "/sprint/", "127.0.0.1:1", headers); page.Code != 200 || !strings.Contains(page.Body.String(), "bd-needs") {
		t.Fatal("board missing")
	}
	board := do(h, "GET", "/api/sprint", "127.0.0.1:1", headers)
	var v boardView
	if err := json.Unmarshal(board.Body.Bytes(), &v); err != nil || !v.CanAnswer {
		t.Fatalf("cannot answer after login: %v", err)
	}
	for _, verdict := range []string{"allow", "deny"} {
		for _, note := range []string{"", "reviewed"} {
			r := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: verdict + " " + note, Risk: []string{"deploy"}})
			body := `{"verdict":"` + verdict + `","reason":"` + note + `"}`
			if other != nil && postAnswer(h, r.ID, body, other).Code != http.StatusForbidden {
				t.Fatal("other outpost session accepted")
			}
			if w := postAnswer(h, r.ID, body, cookie); w.Code != 200 {
				t.Fatal(w.Body.String())
			}
			if d, ok := ask.LoadDecision(r.ID); !ok || d.Verdict != verdict || d.Reason != note || d.Via != ask.ViaBoard {
				t.Fatalf("decision %+v", d)
			}
		}
	}
	return cookie
}

func TestNeedsLoginReturn(t *testing.T) { needsRoundTrip(t, needsTestConsole(t), nil) }
func TestNeedsTwoOutposts(t *testing.T) {
	first := needsRoundTrip(t, needsTestConsole(t), nil)
	needsRoundTrip(t, needsTestConsole(t), first)
}

func TestNeedsLoginRejectsExternal(t *testing.T) {
	h := needsTestConsole(t)
	for _, next := range []string{"https://other.invalid", "//other.invalid", `/\other.invalid`, "/%2fother.invalid"} {
		if loc := needsSignIn(t, h, next).Header.Get("Location"); loc != "/" {
			t.Fatalf("redirect to %q", loc)
		}
	}
}

func TestNeedsCrossSite(t *testing.T) {
	h := needsTestConsole(t)
	req := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: "Confirm?"})
	r := httptest.NewRequest("POST", "/api/sprint/needs/"+req.ID, strings.NewReader(`{"verdict":"allow"}`))
	r.Header.Set("Origin", "https://other.invalid")
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(needsSignIn(t, h, needsReturn).Cookies()[0])
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if _, ok := ask.LoadDecision(req.ID); ok || w.Code != 403 {
		t.Fatalf("cross-site answer %d", w.Code)
	}
}

func TestNeedsContext(t *testing.T) {
	isolateNeedsStore(t)
	req := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedDecision, Title: strings.Repeat("word ", 110) + "end", Refs: []string{"story:abc"}, Sprint: "741", Risk: []string{"deploy"}})
	ns := needsForBoard(time.Now())
	report := raiseNeed(t, ask.NeedSpec{Kind: ask.NeedTriage, Title: "Activity report"})
	report.Approval.Need.Recommend = "see"
	if c := ask.DescribeNeed(report); !report.ClearableReport() || c.Answer != "" {
		t.Fatalf("report must have no command, got %q", c.Answer)
	}
	c := ask.DescribeNeed(req)
	if len(ns) != 1 || ns[0].Description != c.Description || len(strings.Fields(c.Description)) != 100 || !strings.Contains(c.Full, "end") || !strings.Contains(c.Description, "story:abc") || c.Outpost == "" || len(c.Chain) == 0 || len(c.History) == 0 || !strings.HasPrefix(c.Answer, "bashy approve allow ") {
		t.Fatalf("context %+v", c)
	}
}

func TestNeedsLoginMounted(t *testing.T) {
	h := needsTestConsole(t)
	for _, targets := range [][]string{{needsReturn}, {needsReturn, "//other.invalid"}} {
		form := url.Values{"user": {currentOSUser()}, "password": {"fixture"}, "next": targets}
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(form.Encode()))
		r.RemoteAddr = "127.0.0.1:5555"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set(coopauth.HdrForwardedPrefix, "/one")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		want := "/one/"
		if len(targets) == 1 {
			want = "/one" + needsReturn
			cookies := w.Result().Cookies()
			if len(cookies) != 1 || cookies[0].Path != "/one/" {
				t.Fatal("session not scoped to board mount")
			}
		}
		if w.Code != 303 || w.Header().Get("Location") != want {
			t.Errorf("login = %d %q, want %q", w.Code, w.Header().Get("Location"), want)
		}
	}
}

// The chat on the Today page sends a person to sign in; signing in must bring
// them back to Today, with a session, and to no other page.
func TestTodayChatLoginReturnsToToday(t *testing.T) {
	h := needsTestConsole(t)
	refused := do(h, "GET", "/api/today/chat/messages", "127.0.0.1:1", nil)
	var v struct {
		SignInURL string `json:"sign_in_url"`
	}
	if err := json.Unmarshal(refused.Body.Bytes(), &v); err != nil || v.SignInURL == "" {
		t.Fatalf("no sign-in link: %d %s", refused.Code, refused.Body.String())
	}
	u, err := url.Parse(v.SignInURL)
	if err != nil {
		t.Fatal(err)
	}
	next := u.Query().Get("next")
	page := do(h, "GET", "/"+v.SignInURL, "127.0.0.1:1", nil)
	if !strings.Contains(page.Body.String(), `name="next" value="`+next+`"`) {
		t.Fatal("the sign-in page drops the way back to Today")
	}
	resp := needsSignIn(t, h, next)
	if loc := resp.Header.Get("Location"); loc != "/today/" || len(resp.Cookies()) != 1 {
		t.Fatalf("sign-in went to %q with %d cookies, want /today/ with a session", loc, len(resp.Cookies()))
	}
	headers := http.Header{"Cookie": {resp.Cookies()[0].String()}}
	if w := do(h, "GET", "/api/today/chat/messages", "127.0.0.1:1", headers); w.Code != http.StatusOK {
		t.Fatalf("chat after sign-in = %d %s", w.Code, w.Body.String())
	}
}
