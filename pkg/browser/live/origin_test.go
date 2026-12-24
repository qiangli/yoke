package live

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const webOrigin = "https://site.example"

// originHub starts a hub and returns a requester: host "" is the hub's own.
func originHub(t *testing.T) (*Service, func(method, path, host, body string, hdr map[string]string) (int, string)) {
	t.Helper()
	isolateGate(t)
	port := freePort(t)
	svc := New(port)
	if err := svc.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	waitHealthy(t, port)
	return svc, func(method, path, host, body string, hdr map[string]string) (int, string) {
		t.Helper()
		r, err := http.NewRequest(method, "http://"+svc.hub.addr+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			r.Host = host
		}
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
}

// dialHub returns the handshake's status (101 when the socket opened).
func dialHub(t *testing.T, svc *Service, path, host, origin string) (int, *websocket.Conn) {
	t.Helper()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	if host != "" {
		h.Set("Host", host)
	}
	c, resp, err := websocket.DefaultDialer.Dial("ws://"+svc.hub.addr+path, h)
	if err == nil {
		t.Cleanup(func() { c.Close() })
	}
	if resp == nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	return resp.StatusCode, c
}

func TestHubRefusesWebPages(t *testing.T) {
	svc, do := originHub(t)
	_, port, _ := strings.Cut(svc.hub.addr, ":")
	foreign := "site.example:" + port
	js := map[string]string{"Content-Type": "application/json"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{"Content-Type": "application/json"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	const call = `{"method":"tabs","params":{}}`

	for _, p := range []string{"/health", "/connected", "/hubs", "/gate", "/sheet/x"} {
		if c, _ := do("GET", p, foreign, "", nil); c != http.StatusForbidden && c != http.StatusNotFound {
			t.Errorf("GET %s under a foreign name = %d", p, c)
		}
		for _, o := range []string{webOrigin, "null", "http://localhost:3000", "http://" + svc.hub.addr, extOrigin} {
			if c, _ := do("GET", p, "", "", map[string]string{"Origin": o}); c != http.StatusForbidden {
				t.Errorf("GET %s from %s = %d, want 403", p, o, c)
			}
		}
	}
	if c, _ := do("GET", "/connected", "", "", map[string]string{"Sec-Fetch-Site": "cross-site"}); c != http.StatusForbidden {
		t.Errorf("cross-site GET /connected = %d, want 403", c)
	}
	for _, p := range []string{"/dispatch", "/sheet", "/gate", "/dispatch?browser=chrome&profile=1"} {
		for name, c := range map[string]struct {
			host string
			hdr  map[string]string
			want int
		}{
			"foreign name, own origin":   {foreign, with("Origin", "http://"+foreign), 403},
			"foreign name, no origin":    {foreign, js, 403},
			"other site, text":           {"", map[string]string{"Origin": webOrigin, "Content-Type": "text/plain"}, 403},
			"other site, json":           {"", with("Origin", webOrigin), 403},
			"null origin":                {"", with("Origin", "null"), 403},
			"another localhost port":     {"", with("Origin", "http://127.0.0.1:3000"), 403},
			"an extension's page":        {"", with("Origin", extOrigin), 403},
			"cross-site without origin":  {"", with("Sec-Fetch-Site", "cross-site"), 403},
			"text without origin":        {"", map[string]string{"Content-Type": "text/plain"}, 415},
			"no content type":            {"", nil, 415},
			"form without origin":        {"", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, 415},
			"json only in a parameter":   {"", map[string]string{"Content-Type": "text/plain; a=application/json"}, 415},
			"json as a prefix of a type": {"", map[string]string{"Content-Type": "application/jsonx"}, 415},
		} {
			code, body := do("POST", p, c.host, call, c.hdr)
			if code != c.want {
				t.Errorf("POST %s, %s = %d %s, want %d", p, name, code, body, c.want)
			}
			if !strings.Contains(body, "127.0.0.1:"+port) && !strings.Contains(body, "application/json") {
				t.Errorf("POST %s, %s: the refusal names no fix: %q", p, name, body)
			}
		}
	}
	// The command line, as every released client sends it.
	if c, body := do("POST", "/dispatch", "", call, js); c != http.StatusServiceUnavailable || !strings.Contains(body, "not connected") {
		t.Errorf("a command-line dispatch = %d %s", c, body)
	}
	if c, _ := do("POST", "/dispatch", "localhost:"+port, call, map[string]string{"Content-Type": "application/json; charset=utf-8"}); c != http.StatusServiceUnavailable {
		t.Errorf("dispatch by localhost = %d", c)
	}
	for _, p := range []string{"/health", "/connected", "/hubs", "/gate"} {
		if c, _ := do("GET", p, "", "", nil); c != http.StatusOK {
			t.Errorf("GET %s from the command line = %d", p, c)
		}
	}
}

func TestHubSocketsTakeExtensionsOnly(t *testing.T) {
	svc, _ := originHub(t)
	_, port, _ := strings.Cut(svc.hub.addr, ":")
	code, ext := dialHub(t, svc, "/ws", "", extOrigin)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("extension dial = %d", code)
	}
	waitConn := func() *websocket.Conn {
		for i := 0; i < 100; i++ {
			svc.hub.mu.Lock()
			c := svc.hub.conn
			svc.hub.mu.Unlock()
			if c != nil {
				return c
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no extension connection")
		return nil
	}
	first := waitConn()
	for _, p := range []string{"/ws", "/ws?takeover=1", "/mux"} {
		for _, o := range []string{webOrigin, "null", "http://" + svc.hub.addr, "http://localhost:3000", "chrome-extension://", "chrome-extension.site.example"} {
			if code, _ := dialHub(t, svc, p, "", o); code != http.StatusForbidden {
				t.Errorf("%s from %q = %d, want 403", p, o, code)
			}
		}
		if code, _ := dialHub(t, svc, p, "site.example:"+port, extOrigin); code != http.StatusForbidden {
			t.Errorf("%s under a foreign name = %d, want 403", p, code)
		}
	}
	// Without an Origin (no browser) a dial never replaces the extension.
	if code, c := dialHub(t, svc, "/ws?takeover=1", "", ""); code == http.StatusSwitchingProtocols {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := c.ReadMessage(); !websocket.IsCloseError(err, CloseHubBusy) {
			t.Errorf("takeover without an extension origin: %v, want close %d", err, CloseHubBusy)
		}
	}
	// A browser's own headers without an Origin are no program's.
	if _, resp, err := websocket.DefaultDialer.Dial("ws://"+svc.hub.addr+"/ws", http.Header{"Sec-Fetch-Site": {"cross-site"}}); err == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("a browser socket without an origin was not refused: %v", err)
	}
	if waitConn() != first {
		t.Error("the extension was replaced")
	}
	// Every browser's extension, released versions included: the socket has
	// always carried the extension's origin. Connect (takeover) replaces.
	for _, o := range []string{extOrigin, "moz-extension://0f1c2d3e-1111-2222-3333-444455556666", "safari-web-extension://0F1C2D3E-1111-2222-3333-444455556666"} {
		if code, _ := dialHub(t, svc, "/ws?takeover=1", "", o); code != http.StatusSwitchingProtocols {
			t.Errorf("Connect from %s = %d", o, code)
		}
		if code, _ := dialHub(t, svc, "/mux", "", o); code != http.StatusSwitchingProtocols {
			t.Errorf("/mux from %s = %d", o, code)
		}
	}
	_ = ext
}

func TestSheetPagesStillWork(t *testing.T) {
	dir := t.TempDir()
	saved := sheetDir
	sheetDir = func() string { return dir }
	t.Cleanup(func() { sheetDir = saved })
	svc, do := originHub(t)
	sheet := filepath.Join(dir, "form.html")
	if err := os.WriteFile(sheet, []byte(`<meta name="`+SheetSecretsMeta+`" content="pw">hello`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, body := do("POST", "/sheet", "", `{"path":`+string(mustJSON(sheet))+`}`, map[string]string{"Content-Type": "application/json"})
	if code != http.StatusOK {
		t.Fatalf("register = %d %s", code, body)
	}
	u, err := url.Parse(strings.TrimSuffix(body[strings.Index(body, "http"):], "\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	// The browser opens the sheet as a page, from an extension or a link.
	for _, site := range []string{"", "none", "cross-site", "same-origin"} {
		if c, b := do("GET", u.Path, "", "", map[string]string{"Sec-Fetch-Site": site, "Sec-Fetch-Mode": "navigate"}); c != http.StatusOK || !strings.Contains(b, "hello") {
			t.Errorf("sheet, Sec-Fetch-Site %q = %d", site, c)
		}
	}
	// Its own script asks for a secret's status.
	ask := `{"op":"status","name":"pw"}`
	if c, b := do("POST", u.Path+"/secret", "", ask, map[string]string{"Content-Type": "application/json", "Origin": "http://" + svc.hub.addr, "Sec-Fetch-Site": "same-origin"}); c != http.StatusOK {
		t.Errorf("the sheet's own request = %d %s", c, b)
	}
	if c, _ := do("POST", u.Path+"/secret", "", ask, map[string]string{"Content-Type": "application/json", "Origin": webOrigin}); c != http.StatusForbidden {
		t.Errorf("another site's request for a sheet secret = %d", c)
	}
}
