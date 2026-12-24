package webconsole

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"github.com/qiangli/yoke/pkg/webterm"
)

// guardedConsole is the console as an operator starts it, with no extra name.
func guardedConsole(t *testing.T) (srv *httptest.Server, port string) {
	t.Helper()
	for _, name := range []string{"BASHY_HOME", "BASHY_MEET_DIR", "BASHY_ROOM_DIR"} {
		t.Setenv(name, t.TempDir())
	}
	h, closer, err := Handler(Options{Ctx: t.Context(), Scope: t.TempDir(), Terminal: webterm.Options{Shell: []string{"/bin/sh", "-c", "exit 0"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	srv = httptest.NewServer(h)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return srv, u.Port()
}

func guardedCall(t *testing.T, srv *httptest.Server, method, path, host string, header http.Header) (int, string) {
	t.Helper()
	r, err := http.NewRequest(method, srv.URL+path, strings.NewReader(`{"text":"hello"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Host = host
	for k, v := range header {
		r.Header[k] = v
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return resp.StatusCode, string(b)
}

func TestConsoleAnswersOnlyToOurNamesAndPages(t *testing.T) {
	srv, port := guardedConsole(t)
	own, foreign := "localhost:"+port, "outside.example:"+port
	const badName, badPage = "not one of this computer's own names", "comes from another web page"
	forged := func(h http.Header) http.Header {
		for k, v := range map[string]string{"X-Forwarded-Host": "localhost", "X-Forwarded-Prefix": "/apps", "X-Forwarded-For": "127.0.0.1", "Remote-User": "owner@example.com"} {
			h.Set(k, v)
		}
		return h
	}
	routes := []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/healthz"}, {"GET", "/api/apps"}, {"GET", "/files/"}, {"GET", "/term/"}, {"GET", "/api/sprint"},
		{"GET", "/meet/api/rooms"}, {"GET", "/no/such/route"},
		{"POST", "/api/apps"}, {"POST", "/meet/api/rooms/1/post"}, {"POST", "/meet/api/rooms"}, {"POST", "/api/sprint/needs/1"},
	}
	for _, c := range routes {
		for name, h := range map[string]http.Header{
			"rebound name":                 {"Origin": {"http://" + foreign}, "Sec-Fetch-Site": {"same-origin"}},
			"rebound name, forged headers": forged(http.Header{"Origin": {"http://" + foreign}}),
			"rebound name, no origin":      {},
		} {
			if code, body := guardedCall(t, srv, c.method, c.path, foreign, h); code != http.StatusForbidden || !strings.Contains(body, badName) {
				t.Errorf("%s: %s %s = %d %.80q", name, c.method, c.path, code, body)
			}
		}
		if c.method != "POST" {
			continue
		}
		for name, h := range map[string]http.Header{
			"other site":             {"Origin": {"https://outside.example"}, "Content-Type": {"text/plain"}},
			"other server here":      {"Origin": {"http://localhost:1"}, "Content-Type": {"text/plain"}},
			"page without an origin": {"Origin": {"null"}, "Content-Type": {"text/plain"}},
			"origin left out":        {"Sec-Fetch-Site": {"cross-site"}, "Content-Type": {"text/plain"}},
		} {
			if code, body := guardedCall(t, srv, c.method, c.path, own, h); code != http.StatusForbidden || !strings.Contains(body, badPage) {
				t.Errorf("%s: %s %s = %d %.80q", name, c.method, c.path, code, body)
			}
		}
	}
}

func TestConsoleSocketsAnswerOnlyToOurNamesAndPages(t *testing.T) {
	srv, port := guardedConsole(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	own, foreign := "localhost:"+port, "outside.example:"+port
	dial := func(path string, h http.Header) bool {
		c, _, err := websocket.DefaultDialer.Dial("ws://"+addr+path, h)
		if err == nil {
			c.Close()
		}
		return err == nil
	}
	for _, path := range []string{"/term/ws", "/meet/observe?room=1"} {
		for name, h := range map[string]http.Header{
			"rebound name":         {"Host": {foreign}, "Origin": {"http://" + foreign}},
			"rebound, forged":      {"Host": {foreign}, "Origin": {"http://" + foreign}, "X-Forwarded-Host": {"localhost"}},
			"other site":           {"Host": {own}, "Origin": {"https://outside.example"}},
			"other server here":    {"Host": {own}, "Origin": {"http://localhost:1"}},
			"browser, no origin":   {"Host": {own}, "Sec-Fetch-Site": {"cross-site"}},
			"page with no address": {"Host": {own}, "Origin": {"null"}},
		} {
			if dial(path, h) {
				t.Errorf("%s: %s opened", name, path)
			}
		}
	}
	if !dial("/term/ws", http.Header{"Host": {own}, "Origin": {"http://" + own}}) {
		t.Error("our own page could not open the terminal")
	}
	if !dial("/term/ws", http.Header{"Host": {own}}) {
		t.Error("a program could not open the terminal")
	}
}

func TestConsoleKeepsItsOwnWaysIn(t *testing.T) {
	srv, port := guardedConsole(t)
	for _, host := range []string{"localhost:" + port, "127.0.0.1:" + port, "[::1]:" + port, "192.0.2.7:" + port, mdnsName() + ":" + port} {
		if code, body := guardedCall(t, srv, "GET", "/api/apps", host, http.Header{"Origin": {"http://" + host}}); code != http.StatusOK {
			t.Errorf("%s = %d %.80q", host, code, body)
		}
	}
	// A link in a mail or a scanned code opens a page: no Origin, other site.
	if code, _ := guardedCall(t, srv, "GET", "/", "192.0.2.7:"+port, http.Header{"Sec-Fetch-Site": {"cross-site"}, "User-Agent": {"Mozilla/5.0"}}); code != http.StatusOK {
		t.Errorf("link = %d", code)
	}
	// The relay addresses 127.0.0.1 and names the page it published. The check
	// lets it through to the console's own gate, which wants an identity.
	relay := http.Header{"Origin": {"https://front.example"}, "X-Forwarded-Host": {"front.example"}, "X-Forwarded-Proto": {"https"}, "X-Forwarded-Prefix": {"/h/box/app/apps"}}
	if _, body := guardedCall(t, srv, "POST", "/meet/api/rooms", "127.0.0.1:"+port, relay); strings.Contains(body, "another web page") || strings.Contains(body, "own names") {
		t.Errorf("relay stopped by the check: %.120q", body)
	}
	relay.Set("Origin", "https://outside.example")
	if code, body := guardedCall(t, srv, "POST", "/meet/api/rooms", "127.0.0.1:"+port, relay); code != http.StatusForbidden || !strings.Contains(body, "another web page") {
		t.Errorf("other site through the relay = %d %.80q", code, body)
	}
}

// A phone or a second computer opens the LAN console by address or name. It
// gets the sign-in page and its sign-in is judged, not stopped by the check.
func TestLANConsoleIsReachedByAddress(t *testing.T) {
	h, closer, err := Handler(Options{Ctx: t.Context(), RequireLogin: true, Scope: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer() })
	call := func(method, path, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(`{"username":"nobody","password":"wrong"}`))
		r.RemoteAddr = lanPeer
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for _, host := range []string{"192.168.1.20:22749", mdnsName() + ":22749"} {
		if w := call("GET", "/login", host); w.Code != http.StatusOK {
			t.Errorf("sign-in page at %s = %d", host, w.Code)
		}
		if w := call("POST", "/api/login", host); strings.Contains(w.Body.String(), "own names") || strings.Contains(w.Body.String(), "another web page") {
			t.Errorf("sign-in at %s stopped by the check: %s", host, w.Body)
		}
	}
	if w := call("GET", "/login", "outside.example:22749"); w.Code != http.StatusForbidden {
		t.Errorf("sign-in page under a foreign name = %d", w.Code)
	}
}

// The outpost page answers only to its own address and its own pages.
func TestHostPanelAddressesTheOutpostPage(t *testing.T) {
	var host, origin string
	var had bool
	up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		host, origin = r.Host, r.Header.Get("Origin")
		_, had = r.Header["Origin"]
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	port, _ := strconv.Atoi(u.Port())
	h := (&server{}).proxyTo(Panel{Name: "host", ProxyHost: "127.0.0.1", Port: port, hostAdmin: true})
	for _, c := range []struct{ name, origin, want string }{
		{"own page", "http://localhost:22749", "http://" + u.Host},
		{"no origin", "", ""},
		{"other site", "https://outside.example", "https://outside.example"},
	} {
		r := httptest.NewRequest("GET", "http://localhost:22749/api/status", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		if host != u.Host || origin != c.want || had != (c.want != "") {
			t.Errorf("%s: Host %q Origin %q", c.name, host, origin)
		}
	}
}
