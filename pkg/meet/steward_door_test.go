package meet

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qiangli/yoke/pkg/coopauth"
)

// The Steward window's door (Sprint 975): the standalone server admits the
// window's cookie, the secret in a header, outpost's signature on a relayed
// request, and nothing else. The tests drive the server as `meet serve`
// listens it, on a private bashy home, through hostCheckRequests: every route
// it has.

// doorTest is one running standalone server and what it holds.
type doorTest struct {
	ts      *httptest.Server
	server  *StewardDoor
	room    *State
	host    *fakeStewardHost
	reached *atomic.Int32 // dashboard handlers that ran
	secret  string        // as the opener reads it from the file
	port    int
}

// newDoorTest listens the standalone server on a private bashy home.
func newDoorTest(t *testing.T) *doorTest {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	return doorTestServer(t, "")
}

// doorTestServer listens the standalone server on addr, as runMeetServe does:
// the handler, the port, then the secret file.
func doorTestServer(t *testing.T, addr string) *doorTest {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	st := newRoom(t)
	t.Setenv("BASHY_AGENT_MEMORY_DIR", t.TempDir())
	reached := &atomic.Int32{}
	dash, host0 := StewardDashboard, StewardHost
	StewardDashboard = func(context.Context) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"reached":true}`)
		})
	}
	host := &fakeStewardHost{status: StewardStatus{Seat: "vacant", Agents: []StewardAgentOption{}}}
	StewardHost = host
	t.Cleanup(func() { StewardDashboard, StewardHost = dash, host0 })

	door, handler, err := NewStandaloneServer(context.Background(), MountOptions{})
	if err != nil {
		t.Fatalf("standalone server: %v", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen %s: %v", addr, err)
	}
	ts := &httptest.Server{Listener: ln, Config: &http.Server{Handler: handler}}
	ts.Start()
	t.Cleanup(ts.Close)
	d := &doorTest{ts: ts, server: door, room: st, host: host, reached: reached, port: ln.Addr().(*net.TCPAddr).Port}
	t.Cleanup(door.Close)
	if err := door.Announce(d.port); err != nil {
		t.Fatalf("announce: %v", err)
	}
	if path, err := StewardSecretFile(d.port); err == nil {
		if b, err := os.ReadFile(path); err == nil {
			d.secret = strings.TrimSpace(string(b))
		}
	}
	return d
}

func withHeader(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

func withCookie(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: name, Value: value}) }
}

// send is one request with no credential unless an edit adds it. Redirects are
// not followed: the link's own answer is what the tests read. The request is
// cut after a few seconds, so a stream that slipped past the door fails its
// test at once, with what it streamed, instead of hanging the suite.
func (d *doorTest) send(t *testing.T, method, path, body string, edits ...func(*http.Request)) (*http.Response, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, d.ts.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, edit := range edits {
		edit(req)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	b, readErr := io.ReadAll(resp.Body)
	text := string(b)
	if readErr != nil {
		text += "\n(the body was cut: " + readErr.Error() + ")"
	}
	return resp, text
}

// do sends an empty JSON body with a write.
func (d *doorTest) do(t *testing.T, method, path string, edits ...func(*http.Request)) (*http.Response, string) {
	t.Helper()
	if method == http.MethodPost {
		return d.send(t, method, path, `{}`, edits...)
	}
	return d.send(t, method, path, "", edits...)
}

// mint does what the opener does: the secret in the header buys one link.
func (d *doorTest) mint(t *testing.T) string {
	t.Helper()
	resp, body := d.do(t, http.MethodPost, StewardLinkPath, withHeader(StewardTokenHeader, d.secret))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mint with the secret: %d %s", resp.StatusCode, body)
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || out.URL == "" {
		t.Fatalf("mint answered %s (%v)", body, err)
	}
	return out.URL
}

// pathOf is the link as a request line: path and query, never the secret.
func pathOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Path != StewardOpenPath || u.RawQuery == "" {
		t.Fatalf("link %q is not %s with a key (%v)", link, StewardOpenPath, err)
	}
	return u.RequestURI()
}

// open follows nothing: it reads the cookie a link sets.
func (d *doorTest) open(t *testing.T, link string) (*http.Response, *http.Cookie) {
	t.Helper()
	resp, _ := d.do(t, http.MethodGet, pathOf(t, link))
	for _, got := range resp.Cookies() {
		if got.Name == StewardCookie {
			return resp, got
		}
	}
	return resp, nil
}

// relayedBy carries the headers a relayed request arrives with; a signature
// is added separately, so a test can leave it out.
func relayedBy(user, prefix string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set(coopauth.HdrForwardedPrefix, prefix)
		r.Header.Set(coopauth.HdrRemoteUser, user)
		r.Header.Set(coopauth.HdrForwardedHost, "cloud.example")
		r.Header.Set(coopauth.HdrForwardedProto, "https")
	}
}

// outpostSignature signs as outpost does (coopauth's wire contract): HMAC over
// the user, the groups, the prefix and the time.
func outpostSignature(key []byte, user, prefix string, ts int64) func(*http.Request) {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(user + "\n\n" + prefix + "\n" + strconv.FormatInt(ts, 10)))
	return withHeader(coopauth.HdrIdentitySig, hex.EncodeToString(mac.Sum(nil)))
}

func stampedAt(ts int64) func(*http.Request) {
	return withHeader(coopauth.HdrIdentityTs, strconv.FormatInt(ts, 10))
}

func TestStewardDoorRefusesBareReads(t *testing.T) {
	d := newDoorTest(t)
	for _, rq := range hostCheckRequests {
		if rq.method != http.MethodGet || answersWithoutCredential(rq.method, rq.path) {
			continue
		}
		resp, body := d.do(t, rq.method, rq.path)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "bashy steward window open") {
			t.Errorf("bare %s %s: %d %s", rq.method, rq.path, resp.StatusCode, body)
		}
		if strings.Contains(body, d.room.Topic) {
			t.Errorf("bare %s %s answered with the room's data", rq.method, rq.path)
		}
	}
	// A browser navigation reads the same refusal on a page that offers the
	// other way in, the owner's sign-in.
	resp, body := d.do(t, http.MethodGet, "/?app=steward", withHeader("Accept", "text/html"))
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "bashy steward window open") ||
		!strings.Contains(body, `href="/login"`) || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("a navigation to the app: %d %s", resp.StatusCode, body)
	}
	if n := d.reached.Load(); n != 0 {
		t.Errorf("%d dashboard handlers ran for a bare caller", n)
	}
}

func TestStewardDoorRefusesBareWrites(t *testing.T) {
	d := newDoorTest(t)
	for _, rq := range hostCheckRequests {
		if rq.method != http.MethodPost || answersWithoutCredential(rq.method, rq.path) {
			continue
		}
		resp, body := d.do(t, rq.method, rq.path)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "bashy steward window open") {
			t.Errorf("bare %s %s: %d %s", rq.method, rq.path, resp.StatusCode, body)
		}
	}
	if d.host.starts != 0 || d.host.stops != 0 || d.reached.Load() != 0 {
		t.Fatalf("a bare caller started %d, stopped %d and reached the dashboard %d times", d.host.starts, d.host.stops, d.reached.Load())
	}
}

func TestStewardDoorRefusesStreamsAndSockets(t *testing.T) {
	d := newDoorTest(t)
	paths := []string{"/api/sprint/stream", "/api/events", "/observe?room=" + d.room.ID, "/observe-dm?agent=steward",
		"/api/dms/steward/console", "/api/sessions/x/console"}
	for _, path := range paths {
		resp, body := d.do(t, http.MethodGet, path, withHeader("Accept", "text/event-stream"))
		if resp.StatusCode != http.StatusForbidden || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") ||
			strings.Contains(body, "data:") {
			t.Errorf("bare stream %s: %d %q %s", path, resp.StatusCode, resp.Header.Get("Content-Type"), body)
		}
		conn, wsResp, err := (&websocket.Dialer{HandshakeTimeout: 5 * time.Second}).Dial("ws://"+d.ts.Listener.Addr().String()+path, nil)
		if err == nil {
			t.Errorf("bare socket %s was upgraded", path)
			_ = conn.Close()
			continue
		}
		if !errors.Is(err, websocket.ErrBadHandshake) || wsResp == nil || wsResp.StatusCode != http.StatusForbidden {
			t.Errorf("bare socket %s: %v, %v", path, err, wsResp)
		} else {
			_ = wsResp.Body.Close()
		}
	}
	if n := d.reached.Load(); n != 0 {
		t.Errorf("%d handlers behind the door ran for a stream or socket", n)
	}
}

func TestStewardDoorRefusesWrongSecret(t *testing.T) {
	d := newDoorTest(t)
	if len(d.secret) != 64 {
		t.Fatalf("the secret file holds %d bytes, not the 64 of 32 bytes in hex", len(d.secret))
	}
	right := d.secret
	presented := map[string]string{
		"another secret":  strings.Repeat("0", 64),
		"one short":       right[:len(right)-1],
		"one more":        right + "0",
		"a cookie's name": StewardCookie,
	}
	first := ""
	for name, value := range presented {
		resp, body := d.do(t, http.MethodGet, "/api/rooms", withHeader(StewardTokenHeader, value))
		if resp.StatusCode != http.StatusForbidden || strings.Contains(body, d.room.Topic) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
		if first == "" {
			first = body
		} else if body != first {
			t.Errorf("%s: the refusal differs (%s) from the first (%s)", name, body, first)
		}
	}
	// minting with a wrong secret buys nothing
	if resp, body := d.do(t, http.MethodPost, StewardLinkPath, withHeader(StewardTokenHeader, right[:len(right)-1])); resp.StatusCode != http.StatusForbidden || strings.Contains(body, "http") {
		t.Errorf("mint with a wrong secret: %d %s", resp.StatusCode, body)
	}
	// the right one is answered
	if resp, body := d.do(t, http.MethodGet, "/api/rooms", withHeader(StewardTokenHeader, right)); resp.StatusCode != http.StatusOK {
		t.Errorf("the secret in the header: %d %s", resp.StatusCode, body)
	}
}

func TestStewardDoorLinkIsOneTime(t *testing.T) {
	d := newDoorTest(t)
	link := d.mint(t)
	resp, c := d.open(t, link)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/?app=steward" {
		t.Fatalf("opening the link: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if c == nil {
		t.Fatal("opening the link set no " + StewardCookie + " cookie")
	}
	if resp, body := d.do(t, http.MethodGet, pathOf(t, link)); resp.StatusCode != http.StatusForbidden || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("the same link again: %d %q %s", resp.StatusCode, resp.Header.Values("Set-Cookie"), body)
	}
	// a link from nowhere is refused the same way
	if resp, body := d.do(t, http.MethodGet, StewardOpenPath+"?k=AAAA"); resp.StatusCode != http.StatusForbidden || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("a made-up link: %d %s", resp.StatusCode, body)
	}
}

func TestStewardDoorLinkExpires(t *testing.T) {
	old := stewardLinkTTL
	stewardLinkTTL = 30 * time.Millisecond
	t.Cleanup(func() { stewardLinkTTL = old })
	d := newDoorTest(t)
	link := d.mint(t)
	time.Sleep(150 * time.Millisecond)
	if resp, body := d.do(t, http.MethodGet, pathOf(t, link)); resp.StatusCode != http.StatusForbidden || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("an expired link: %d %s", resp.StatusCode, body)
	}
	// a made-up key is refused too, and a new link is a new key
	if resp, _ := d.do(t, http.MethodGet, StewardOpenPath+"?k=AAAA"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a made-up link: %d", resp.StatusCode)
	}
	if again := d.mint(t); again == link {
		t.Errorf("the same link was minted twice: %s", link)
	}
}

func TestStewardDoorRestartEndsCookiesAndLinks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	first := doorTestServer(t, "")
	addr := first.ts.Listener.Addr().String()
	link := first.mint(t)
	resp, c := first.open(t, link)
	if resp.StatusCode != http.StatusSeeOther || c == nil {
		t.Fatalf("first start: %d %v", resp.StatusCode, c)
	}
	oldCookie, oldSecret := c.Value, first.secret
	first.ts.Close()
	first.server.Close()

	// The server restarts on the same port: same file, new secret.
	second := doorTestServer(t, addr)
	if second.secret == "" || second.secret == oldSecret {
		t.Fatalf("the restart kept the old secret (%d bytes now)", len(second.secret))
	}
	for name, edit := range map[string]func(*http.Request){
		"old cookie": withCookie(StewardCookie, oldCookie),
		"old secret": withHeader(StewardTokenHeader, oldSecret),
	} {
		if resp, body := second.do(t, http.MethodGet, "/api/rooms", edit); resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s after the restart: %d %s", name, resp.StatusCode, body)
		}
	}
	if resp, _ := second.do(t, http.MethodGet, pathOf(t, link)); resp.StatusCode != http.StatusForbidden || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("the old link after the restart: %d", resp.StatusCode)
	}
	// and the new start's own ways in work
	if resp, body := second.do(t, http.MethodGet, "/api/rooms", withHeader(StewardTokenHeader, second.secret)); resp.StatusCode != http.StatusOK {
		t.Errorf("the new secret: %d %s", resp.StatusCode, body)
	}
	if resp, c := second.open(t, second.mint(t)); resp.StatusCode != http.StatusSeeOther || c == nil || c.Value == oldCookie {
		t.Errorf("a new link after the restart: %d %v", resp.StatusCode, c)
	}
}

func TestStewardDoorGoodPath(t *testing.T) {
	d := newDoorTest(t)
	link := d.mint(t)
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "http" || u.Host != d.ts.Listener.Addr().String() || strings.Contains(link, d.secret) {
		t.Fatalf("link %q does not lead to this server, or carries the secret (%v)", link, err)
	}
	resp, c := d.open(t, link)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/?app=steward" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("opening the link: %d %q %q", resp.StatusCode, resp.Header.Get("Location"), resp.Header.Get("Cache-Control"))
	}
	if c == nil {
		t.Fatal("no " + StewardCookie + " cookie was set")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Secure || c.Value == d.secret || strings.Contains(c.Value, d.secret) {
		t.Errorf("cookie %+v", c)
	}
	// With that cookie the Steward routes and the rooms answer.
	for _, path := range []string{"/", "/api/steward", "/api/rooms", "/api/dms", "/api/sprint", "/api/inbox"} {
		resp, body := d.do(t, http.MethodGet, path, withCookie(StewardCookie, c.Value))
		if resp.StatusCode != http.StatusOK {
			t.Errorf("with the cookie %s: %d %s", path, resp.StatusCode, body)
		}
		if strings.Contains(body, d.secret) {
			t.Errorf("%s put the secret on a page", path)
		}
	}
	if resp, body := d.do(t, http.MethodGet, "/api/steward", withCookie(StewardCookie, c.Value)); !strings.Contains(body, `"seat":"vacant"`) {
		t.Errorf("the steward status behind the door: %d %s", resp.StatusCode, body)
	}
	// A cookie that is not this start's opens nothing.
	if resp, _ := d.do(t, http.MethodGet, "/api/rooms", withCookie(StewardCookie, c.Value+"x")); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a changed cookie: %d", resp.StatusCode)
	}
}

func TestStewardDoorSecretStaysHidden(t *testing.T) {
	d := newDoorTest(t)
	if d.secret == "" {
		t.Fatal("the server wrote no secret file")
	}
	path, err := StewardSecretFile(d.port)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() || runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 { // Windows has no such bits; the profile folder's own access list applies
		t.Fatalf("secret file %s: %v, mode %v", path, err, fi)
	}

	// Everything the server says while the door works, logs included.
	var logs bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })
	link := d.mint(t)
	resp, c := d.open(t, link)
	said := []string{link, resp.Header.Get("Location"), c.String()}
	for _, r := range []struct {
		method, path string
		edits        []func(*http.Request)
	}{
		{http.MethodGet, "/", nil},
		{http.MethodGet, "/?app=steward", []func(*http.Request){withHeader("Accept", "text/html")}},
		{http.MethodGet, StewardOpenPath + "?k=AAAA", nil},
		{http.MethodPost, StewardLinkPath, []func(*http.Request){withHeader(StewardTokenHeader, "wrong")}},
		{http.MethodGet, "/", []func(*http.Request){withCookie(StewardCookie, c.Value)}},
		{http.MethodPost, "/api/steward/stop", []func(*http.Request){withCookie(StewardCookie, c.Value)}},
	} {
		resp, body := d.do(t, r.method, r.path, r.edits...)
		said = append(said, body, resp.Header.Get("Location"))
		said = append(said, resp.Header.Values("Set-Cookie")...)
	}
	// and what the opener's own helper returns and says
	got, err := OpenStewardWindow(t.Context(), d.ts.Listener.Addr().String())
	if err != nil {
		t.Fatalf("the opener's link: %v", err)
	}
	pathOf(t, got)
	said = append(said, got)
	t.Setenv("BASHY_HOME", t.TempDir())
	_, err = OpenStewardWindow(t.Context(), d.ts.Listener.Addr().String())
	if err == nil {
		t.Error("the opener got a link with no secret file")
	} else {
		said = append(said, err.Error())
	}
	said = append(said, logs.String())
	for _, s := range said {
		if strings.Contains(s, d.secret) {
			t.Errorf("the secret is in: %.120s", s)
		}
	}

	// A server that ends by its command removes the file. (One killed by a
	// signal cannot: the live check on the built server showed SIGTERM ends
	// it outright, and the next start's file replaces the dead secret.)
	d.server.Close()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the secret file is still there after the server ended: %v", err)
	}
}

func TestStewardDoorCommandLineCaller(t *testing.T) {
	d := newDoorTest(t)
	token := withHeader(StewardTokenHeader, d.secret)
	for _, path := range []string{"/api/rooms", "/api/rooms/" + d.room.ID, "/api/agents", "/api/steward", "/api/sprint"} {
		if resp, body := d.do(t, http.MethodGet, path, token); resp.StatusCode != http.StatusOK {
			t.Errorf("command line GET %s: %d %s", path, resp.StatusCode, body)
		}
	}
	if resp, body := d.send(t, http.MethodPost, "/api/steward/start", `{"agent":"codex","confirm":"4"}`, token); resp.StatusCode != http.StatusAccepted {
		t.Errorf("command line POST /api/steward/start: %d %s", resp.StatusCode, body)
	}
	if resp, body := d.do(t, http.MethodPost, "/api/steward/stop", token); resp.StatusCode != http.StatusAccepted {
		t.Errorf("command line POST /api/steward/stop: %d %s", resp.StatusCode, body)
	}
	if d.host.starts != 1 || d.host.stops != 1 {
		t.Errorf("start %d, stop %d", d.host.starts, d.host.stops)
	}
	// and its socket is upgraded
	conn, wsResp, err := (&websocket.Dialer{}).Dial("ws://"+d.ts.Listener.Addr().String()+"/observe?room="+d.room.ID, http.Header{StewardTokenHeader: {d.secret}})
	if err != nil {
		if wsResp != nil {
			t.Errorf("command line socket: %v (%d)", err, wsResp.StatusCode)
		} else {
			t.Errorf("command line socket: %v", err)
		}
	} else {
		_ = conn.Close()
	}
}

func TestStewardDoorHealthProbeOpen(t *testing.T) {
	d := newDoorTest(t)
	resp, body := d.do(t, http.MethodGet, "/healthz")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != `{"ok":true,"service":"bashy-meet"}` {
		t.Errorf("health probe: %d %q", resp.StatusCode, body)
	}
	// The probe is one route and one method: nothing beside it is open.
	for _, rq := range []struct{ method, path string }{{"POST", "/healthz"}, {"GET", "/healthz/"}, {"GET", "/healthz/../api/rooms"}, {"GET", "//healthz"}} {
		resp, _ := d.do(t, rq.method, rq.path)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s beside the probe: %d", rq.method, rq.path, resp.StatusCode)
		}
	}
}

func TestStewardDoorNotBehindConsole(t *testing.T) {
	newRoom(t)
	h := HandlerWith(context.Background(), MountOptions{Gate: func(h http.Handler) http.Handler { return h }})
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	for _, path := range []string{"/api/rooms", "/healthz"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("the room behind the console, %s: %d", path, resp.StatusCode)
		}
	}
}

func TestStewardDoorRelayNeedsOutpostSignature(t *testing.T) {
	const prefix = "/matrix/h/host/app/meet"
	key := []byte("the-key-outpost-signs-with")
	// serveGuard reads the server's own secret when the mux is built.
	t.Setenv("BASHY_MEET_SSO_SECRET", string(key))
	d := newDoorTest(t)
	owner, ts := os.Getenv("USER"), time.Now().Unix()

	// The relay's headers alone, naming the owner: the private chat included.
	for name, sign := range map[string][]func(*http.Request){
		"unsigned":              {stampedAt(ts)},
		"another key":           {stampedAt(ts), outpostSignature([]byte("another key"), owner, prefix, ts)},
		"stale":                 {stampedAt(ts - 3600), outpostSignature(key, owner, prefix, ts-3600)},
		"moved to another time": {stampedAt(ts), outpostSignature(key, owner, prefix, ts-3600)},
		"over another prefix":   {stampedAt(ts), outpostSignature(key, owner, "/matrix/h/host/app/apps", ts)},
	} {
		for _, path := range []string{"/api/rooms", "/api/dms/steward"} {
			resp, body := d.do(t, http.MethodGet, path, append([]func(*http.Request){relayedBy(owner, prefix)}, sign...)...)
			if resp.StatusCode != http.StatusForbidden || strings.Contains(body, d.room.Topic) {
				t.Errorf("relayed, %s, %s: %d %s", name, path, resp.StatusCode, body)
			}
		}
	}
	if n := d.reached.Load(); n != 0 {
		t.Errorf("%d handlers behind the door ran for an unsigned relayed request", n)
	}

	// Signed as outpost signs it: answered, as before the door.
	signed := []func(*http.Request){relayedBy(owner, prefix), stampedAt(ts), outpostSignature(key, owner, prefix, ts)}
	if resp, body := d.do(t, http.MethodGet, "/api/rooms", signed...); resp.StatusCode != http.StatusOK {
		t.Errorf("a relayed request outpost signed: %d %s", resp.StatusCode, body)
	}
	// The steward controls stay the owner's own, as before: a relayed caller
	// is refused there after the door, by the steward gate.
	if resp, body := d.do(t, http.MethodGet, "/api/steward", signed...); resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "owner") {
		t.Errorf("steward control through the relay: %d %s", resp.StatusCode, body)
	}
}

func TestStewardDoorRelayReadsOutpostsOwnKey(t *testing.T) {
	// The meet unit is given no secret: the server verifies with the key
	// outpost keeps for its app, which webconsole reads for it.
	const prefix = "/matrix/h/host/app/meet"
	key := []byte("the-key-in-outposts-config")
	old := OutpostAppKeys
	OutpostAppKeys = func(app string) [][]byte {
		if app != "meet" {
			return nil
		}
		return [][]byte{key}
	}
	t.Cleanup(func() { OutpostAppKeys = old })
	d := newDoorTest(t)
	owner, ts := os.Getenv("USER"), time.Now().Unix()
	signed := []func(*http.Request){relayedBy(owner, prefix), stampedAt(ts), outpostSignature(key, owner, prefix, ts)}
	if resp, body := d.do(t, http.MethodGet, "/api/rooms", signed...); resp.StatusCode != http.StatusOK {
		t.Errorf("a relayed request signed with outpost's own key: %d %s", resp.StatusCode, body)
	}
	if resp, _ := d.do(t, http.MethodGet, "/api/rooms", relayedBy(owner, prefix)); resp.StatusCode != http.StatusForbidden {
		t.Errorf("the same headers with no signature: %d", resp.StatusCode)
	}
}

func TestStewardDoorServeWritesItsSecretFile(t *testing.T) {
	// runMeetServe is the listener itself: bind, then write, and remove on stop.
	t.Setenv("BASHY_HOME", t.TempDir())
	newRoom(t)
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()
	_, portText, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portText)
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	var out bytes.Buffer
	go func() { errc <- runMeetServe(ctx, &out, "meet", "127.0.0.1", port) }()

	// The supervisor's probe tells when the listener is up.
	deadline := time.Now().Add(10 * time.Second)
	up := false
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/healthz")
		if err == nil {
			_ = resp.Body.Close()
			if up = resp.StatusCode == http.StatusOK; up {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !up {
		cancel()
		t.Fatalf("meet serve did not come up on %s: %s", addr, out.String())
	}
	path, err := StewardSecretFile(port)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(b))) != 64 {
		t.Fatalf("secret file after start: %v, %d bytes", err, len(b))
	}
	bare, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = bare.Body.Close()
	if bare.StatusCode != http.StatusForbidden {
		t.Errorf("a bare caller on the listener: %d", bare.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/", nil)
	req.Header.Set(StewardTokenHeader, strings.TrimSpace(string(b)))
	served, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = served.Body.Close()
	if served.StatusCode != http.StatusOK {
		t.Errorf("the secret in the header on the listener: %d", served.StatusCode)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("meet serve: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the secret file outlived the server: %v", err)
	}
	if strings.Contains(out.String(), strings.TrimSpace(string(b))) {
		t.Errorf("meet serve printed its secret: %s", out.String())
	}
}
