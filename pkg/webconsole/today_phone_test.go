package webconsole

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
)

func todayPhoneFixture(t *testing.T) (http.Handler, *server, *http.Cookie, string) {
	t.Helper()
	isolateNeedsStore(t)
	h, s, _ := newTodayChatTestServer(t)
	s.pairing = newPairStore(filepath.Join(t.TempDir(), "pair.json"))
	_, secret, err := s.pairing.issueTicket([]string{"today"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.pairing.redeem(secret, "phone", "test")
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.sessions.Mint(deviceSubject(currentOSUser(), d.ID))
	if err != nil {
		t.Fatal(err)
	}
	return h, s, &http.Cookie{Name: sessionCookie, Value: token}, d.ID
}

func TestTodayPhonePass(t *testing.T) {
	h, s, c, _ := todayPhoneFixture(t)
	if landingFor([]string{"today", "meet"}) != "/today/" || landingFor(defaultDeviceScope) != "/" {
		t.Error("wrong landing")
	}
	for _, path := range []string{"/today/", "/today/feed", "/today/data.json", "/today/view.json", "/today/stream", "/today.js", "/today_chat.js", "/pulse.js", "/api/today/chat/messages"} {
		if !s.scopeAllows([]string{"today"}, path) {
			t.Error("not admitted", path)
		}
	}
	for _, path := range []string{"/api/pair", "/api/today/chat/session", "/api/today/chat/assistant", "/api/today/chat/assistant/signin", "/api/today/chat/projects", "/api/today/chat/assistant/options", "/api/shape/today/edit", "/shape/today/", "/today/shell", "/term/", "/files/", "/api/sprint/answer"} {
		if s.scopeAllows([]string{"today"}, path) {
			t.Error("unexpected grant", path)
		}
	}
	for _, path := range []string{"/api/pair", "/api/today/chat/session", "/api/today/chat/assistant", "/api/today/chat/assistant/signin", "/api/today/chat/messages", "/today/view.json"} {
		w := teamReq(h, "POST", path, "localhost", "http://localhost", `{"text":"send","seat":"assistant","unattended":true}`, c, false)
		if w.Code != 403 {
			t.Errorf("%s got %d", path, w.Code)
		}
	}
	w := teamReq(h, "GET", "/api/today/chat/messages", "localhost", "", "", c, false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"phone":true`) || strings.Contains(w.Body.String(), `"can_start":true`) {
		t.Error("phone view", w.Code)
	}
	_, secret, err := s.pairing.issueTicket([]string{"today"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{303, 403} {
		w := httptest.NewRecorder()
		s.handlePairRedeem(w, httptest.NewRequest("GET", "http://localhost/pair/redeem?t="+secret, nil))
		if w.Code != want || want == 303 && w.Header().Get("Location") != "/today/" {
			t.Fatal(w.Code)
		}
	}
}

func TestTodayPhoneStream(t *testing.T) {
	_, s, c, id := todayPhoneFixture(t)
	_, secret, err := s.pairing.issueTicket([]string{"today"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.pairing.redeem(secret, "second", "test")
	if err != nil {
		t.Fatal(err)
	}
	feed := &todayStreamFeed{record: todayRecordFor("1", "", "one")}
	srv := httptest.NewServer(s.consoleGate(http.StripPrefix("/today", s.todayFrameHandler(feed))))
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/today/stream", nil)
	req.AddCookie(c)
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	done := make(chan struct{})
	go func() { io.Copy(io.Discard, res.Body); close(done) }()
	if _, err = s.pairing.revoke(id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("revoked phone kept stream")
	}
	if _, ok := s.pairing.mustLoad(t).findDevice(other.ID, time.Now()); !ok {
		t.Fatal("other device lost")
	}
}

// TestTodayScopeInstallPaths covers the mounted resources and keeps other Today
// endpoints closed. Console-wide page assets are independently available.
func TestTodayScopeInstallPaths(t *testing.T) {
	h, s, c, _ := todayPhoneFixture(t)
	for _, path := range []string{"/today", "/today/", "/today/index.html", "/today/data.json", "/today/view.json", "/today/feed", "/today/stream", "/today.js", "/today_chat.js", "/pulse.js", "/today-sw.js", "/offline.html", "/today/today.webmanifest"} {
		t.Run(path, func(t *testing.T) {
			if !s.scopeAllows([]string{"today"}, path) {
				t.Error("today scope refused", path)
			}
			if s.scopeAllows([]string{"meet"}, path) {
				t.Error("without today admitted", path)
			}
		})
	}
	for _, path := range []string{"/today/unknown", "/today/site.json", "/api/today/chat/session", "/today/today-sw.js", "/today/offline.html"} {
		if s.scopeAllows([]string{"today"}, path) {
			t.Error("unexpected grant", path)
		}
	}
	w := teamReq(h, "GET", "/today/unknown", "localhost", "", "", c, false)
	if w.Code != http.StatusForbidden || !strings.Contains(strings.ToLower(w.Body.String()), "computer") || strings.Contains(strings.ToLower(w.Body.String()), "re-pair") {
		t.Errorf("misleading refusal: %d %s", w.Code, w.Body.String())
	}
	for _, path := range []string{"/today/today.webmanifest", "/today/today-sw.js", "/today/offline.html"} {
		w := teamReq(h, "POST", path, "localhost", "http://localhost", "", c, false)
		if w.Code != http.StatusForbidden {
			t.Errorf("POST %s = %d", path, w.Code)
		}
	}
}

func TestTodayPhoneMountedManifest(t *testing.T) {
	_, s, c, _ := todayPhoneFixture(t)
	h := s.consoleGate(coopauth.Mount("/today", s.todayFrameHandler(http.NotFoundHandler())))
	w := teamReq(h, "GET", "/today/today.webmanifest", "localhost", "", "", c, false)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/manifest+json" {
		t.Fatalf("mounted manifest: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
}
