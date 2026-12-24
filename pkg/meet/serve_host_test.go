package meet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gorilla/websocket"
)

// One request per route group of the standalone server.
var hostCheckRequests = []struct{ method, path string }{
	{"GET", "/"}, {"GET", "/r/1"}, {"GET", "/healthz"}, {"GET", "/no/such/route"},
	{"GET", "/observe?room=1"}, {"GET", "/observe-dm?agent=codex"},
	{"GET", "/api/rooms"}, {"POST", "/api/rooms"}, {"GET", "/api/rooms/1"},
	{"GET", "/api/rooms/1/brief"}, {"POST", "/api/rooms/1/brief"}, {"POST", "/api/rooms/1/post"},
	{"POST", "/api/rooms/1/invite"}, {"POST", "/api/rooms/1/kick"}, {"POST", "/api/rooms/1/mark"},
	{"POST", "/api/rooms/1/address"}, {"POST", "/api/rooms/1/recall"}, {"POST", "/api/rooms/1/round"},
	{"POST", "/api/rooms/1/poll"}, {"POST", "/api/rooms/1/ask"}, {"POST", "/api/rooms/1/converge"},
	{"POST", "/api/rooms/1/open"}, {"POST", "/api/rooms/1/close"}, {"GET", "/api/rooms/1/actions"},
	{"POST", "/api/rooms/1/actions/adopt"}, {"POST", "/api/rooms/1/actions/reconcile"}, {"POST", "/api/rooms/1/actions/outcome"},
	{"GET", "/api/agents"}, {"GET", "/api/events"},
	{"GET", "/api/dms"}, {"POST", "/api/dms"}, {"GET", "/api/dms/codex"}, {"GET", "/api/dms/codex/console"},
	{"POST", "/api/dms/codex/messages"}, {"POST", "/api/dms/codex/work"}, {"POST", "/api/dms/codex/recall"},
	{"GET", "/api/steward"}, {"POST", "/api/steward/start"}, {"POST", "/api/steward/stop"}, {"GET", "/api/steward/trip"},
	{"GET", "/login"}, {"POST", "/api/login"}, {"GET", "/api/sprint"}, {"GET", "/api/sprint/stream"}, {"POST", "/api/sprint/needs/1"},
	{"GET", "/api/sessions/x/console"}, {"POST", "/api/sessions/x/steer"}, {"POST", "/api/sessions/x/interrupt"},
	{"POST", "/api/sessions/x/pause"}, {"POST", "/api/sessions/x/resume"}, {"POST", "/api/sessions/x/kill"},
	{"POST", "/api/shape/auto"}, {"GET", "/api/inbox"}, {"POST", "/api/voice/transcribe"}, {"GET", "/agents.js"},
	{"GET", "/api/klatch/rooms/1"}, {"POST", "/api/klatch/rooms/1"},
}

func hostCheckServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	t.Setenv("BASHY_MEET_KLATCH_PREFIX", "/klatch")
	t.Setenv("BASHY_MEET_KLATCH_SECRET", "fixture")
	newRoom(t)
	var reached atomic.Int32
	saved := StewardDashboard
	StewardDashboard = func(context.Context) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached.Add(1) })
	}
	t.Cleanup(func() { StewardDashboard = saved })
	return serveTest(t), &reached
}

func forgeOwnHost(h http.Header) {
	h.Set("X-Forwarded-Host", "localhost")
	h.Set("Forwarded", "host=localhost")
	h.Set("X-Original-Host", "localhost")
	h.Set("X-Forwarded-For", "127.0.0.1")
	h.Set("X-Forwarded-Prefix", "/meet")
	h.Set("Remote-User", "owner@example.com")
	h.Set("Remote-Groups", "admin")
}

func TestServeRefusesNamesThatAreNotOurs(t *testing.T) {
	srv, reached := hostCheckServer(t)
	_, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	const refusal = "not one of this computer's own names"
	for _, forged := range []bool{false, true} {
		for _, c := range hostCheckRequests {
			req, err := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "outside.example:" + port
			req.Header.Set("Origin", "http://"+req.Host)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("Content-Type", "application/json")
			if forged {
				forgeOwnHost(req.Header)
			}
			ctx, cancel := context.WithCancel(t.Context())
			resp, err := srv.Client().Do(req.WithContext(ctx))
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			buf := make([]byte, 1024)
			n, _ := resp.Body.Read(buf)
			cancel()
			resp.Body.Close()
			body := string(buf[:n])
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, refusal) {
				t.Errorf("%s %s forged=%v: status %d body %q", c.method, c.path, forged, resp.StatusCode, body)
			}
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests reached the Steward window", n)
	}
}

func TestServeSocketsRefuseNamesThatAreNotOurs(t *testing.T) {
	srv, _ := hostCheckServer(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, port, _ := strings.Cut(addr, ":")
	for _, path := range []string{"/observe?room=1", "/observe-dm?agent=codex", "/api/sessions/x/console"} {
		for _, forged := range []bool{false, true} {
			h := http.Header{"Host": {"outside.example:" + port}, "Origin": {"http://outside.example:" + port}}
			if forged {
				forgeOwnHost(h)
			}
			conn, resp, err := websocket.DefaultDialer.Dial("ws://"+addr+path, h)
			if err == nil {
				conn.Close()
				t.Errorf("%s forged=%v: the socket opened", path, forged)
				continue
			}
			if resp == nil || resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s forged=%v: %v %v", path, forged, resp, err)
			}
		}
	}
}

func TestServeAnswersToOurNames(t *testing.T) {
	srv, reached := hostCheckServer(t)
	u, _ := url.Parse(srv.URL)
	for _, host := range []string{"localhost:" + u.Port(), u.Host, "127.0.0.1", "[::1]:" + u.Port(), "192.0.2.7:" + u.Port()} {
		for _, path := range []string{"/healthz", "/api/rooms", "/api/dms"} {
			req, _ := http.NewRequest("GET", srv.URL+path, nil)
			req.Host = host
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("%s %s: %d", host, path, resp.StatusCode)
			}
		}
	}
	for _, path := range []string{"/api/inbox", "/api/sessions/x/steer"} {
		before := reached.Load()
		resp, body := doJSON(t, srv, "POST", path, map[string]string{})
		if resp.StatusCode != http.StatusOK || reached.Load() != before+1 {
			t.Errorf("Steward window %s: %d %s", path, resp.StatusCode, body)
		}
	}
	conn, _, err := websocket.DefaultDialer.Dial("ws://"+u.Host+"/observe?room=1", http.Header{"Host": {"localhost:" + u.Port()}, "Origin": {"http://localhost:" + u.Port()}})
	if err != nil {
		t.Fatalf("own socket: %v", err)
	}
	conn.Close()
}

// The console mounts the room behind its own sign-in, reached from a phone
// under a name this server does not know. The check must not apply there.
func TestMountedRoomKeepsItsOwnGate(t *testing.T) {
	newRoom(t)
	h := HandlerWith(t.Context(), MountOptions{Gate: func(next http.Handler) http.Handler { return next }})
	r := httptest.NewRequest("GET", "http://console.example/api/rooms", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("mounted room: %d %s", w.Code, w.Body)
	}
}

func TestServeRefusesWritesAndSocketsFromOtherPages(t *testing.T) {
	srv, reached := hostCheckServer(t)
	addr := strings.TrimPrefix(srv.URL, "http://")
	_, port, _ := strings.Cut(addr, ":")
	for name, origin := range map[string]string{"other site": "https://outside.example", "other server here": "http://localhost:1", "no address": "null"} {
		for _, c := range hostCheckRequests {
			if c.method != "POST" {
				continue
			}
			req, err := http.NewRequest(c.method, srv.URL+c.path, strings.NewReader(`{"text":"hello"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Host = "localhost:" + port
			req.Header.Set("Origin", origin)
			req.Header.Set("Content-Type", "text/plain")
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 1024)
			n, _ := resp.Body.Read(buf)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(buf[:n]), "another web page") {
				t.Errorf("%s: %s = %d %.80q", name, c.path, resp.StatusCode, buf[:n])
			}
		}
		for _, path := range []string{"/observe?room=1", "/observe-dm?agent=codex"} {
			if conn, _, err := websocket.DefaultDialer.Dial("ws://"+addr+path, http.Header{"Host": {"localhost:" + port}, "Origin": {origin}}); err == nil {
				conn.Close()
				t.Errorf("%s: %s opened", name, path)
			}
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests reached the Steward window", n)
	}
}
