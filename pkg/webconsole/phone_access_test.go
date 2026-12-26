package webconsole

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/websession"
)

type phoneFixture struct {
	t     *testing.T
	p     *phoneAccess
	s     *server
	local *httptest.Server
	owner *http.Cookie
	lan   string
	netID string
	auth  bool
}

func phoneTest(t *testing.T) *phoneFixture {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	l, err := net.Listen("tcp4", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	f := &phoneFixture{t: t, lan: "http://" + net.JoinHostPort("localhost", strconv.Itoa(port)), netID: "network-a", auth: true}
	f.start(port)
	t.Cleanup(func() { f.stop() })
	return f
}
func (f *phoneFixture) start(port int) {
	path := filepath.Join(os.Getenv("BASHY_HOME"), "pairing.json")
	f.p = newPhoneAccess(path, port)
	f.p.address = func() string { return net.IPv4(127, 0, 0, 1).String() }
	f.p.network = func() (phoneNetwork, error) {
		if f.netID == "" {
			return phoneNetwork{}, fmt.Errorf("network unknown")
		}
		return phoneNetwork{ip: net.IPv4(127, 0, 0, 1).String(), name: "desk.local", id: f.netID}, nil
	}
	f.p.canLogin = func() bool { return f.auth }
	var err error
	var h http.Handler
	var closeHandler func() error
	f.s, h, closeHandler, err = newHandler(Options{Ctx: f.t.Context(), Port: port, phone: f.p, Sessions: websession.NewStore(time.Hour, []byte("test sessions"))})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { closeHandler() })
	f.local = httptest.NewServer(h)
	f.owner = f.cookie(currentOSUser())
	f.p.start(f.s, h)
}
func (f *phoneFixture) stop() { f.p.stop(); f.local.Close() }
func (f *phoneFixture) cookie(user string) *http.Cookie {
	token, err := f.s.sessions.Mint(user)
	if err != nil {
		f.t.Fatal(err)
	}
	return &http.Cookie{Name: sessionCookie, Value: token}
}
func (f *phoneFixture) request(method, target, body, origin, host string, c *http.Cookie, want int) string {
	f.t.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if c != nil {
		req.AddCookie(c)
	}
	if host != "" {
		req.Host = host
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		f.t.Fatalf("%s: got %d want %d %.120s", req.URL.Path, resp.StatusCode, want, b)
	}
	if req.URL.Path == pairRedeemPath && resp.Header.Get("Referrer-Policy") != "no-referrer" {
		f.t.Fatal("missing referrer policy")
	}
	return string(b)
}
func (f *phoneFixture) post(path, body string, want int) string {
	f.t.Helper()
	return f.request("POST", f.local.URL+path, body, f.local.URL, "", f.owner, want)
}
func (f *phoneFixture) status() string {
	return f.request("GET", f.local.URL+"/api/phone", "", "", "", f.owner, 200)
}
func (f *phoneFixture) allow(want int) string {
	f.t.Helper()
	var st struct{ Review string }
	if err := json.Unmarshal([]byte(f.status()), &st); err != nil {
		f.t.Fatal(err)
	}
	return f.post("/api/phone", fmt.Sprintf(`{"enabled":true,"review":%q}`, st.Review), want)
}
func (f *phoneFixture) mint() string {
	f.t.Helper()
	var data struct{ Addresses []pairAddress }
	if err := json.Unmarshal([]byte(f.post("/api/pair", `{"scope":["meet"]}`, 200)), &data); err != nil || len(data.Addresses) != 2 {
		f.t.Fatal("missing codes", err)
	}
	return data.Addresses[1].URL
}
func (f *phoneFixture) check(open bool) {
	f.t.Helper()
	c, err := net.DialTimeout("tcp4", strings.TrimPrefix(f.lan, "http://"), time.Second)
	if err == nil {
		c.Close()
	}
	if (err == nil) != open {
		f.t.Fatalf("expected listener open %v: %v", open, err)
	}
}
func (f *phoneFixture) device(name string) device {
	_, secret, err := f.s.pairing.issueTicket([]string{"terminal"}, 0, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	d, err := f.s.pairing.redeem(secret, name, "test")
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}
func TestPhoneHomeNetwork(t *testing.T) {
	f := phoneTest(t)
	f.device("older")
	f.allow(200)
	f.check(true)
	change := func(id string, open bool) {
		t.Helper()
		f.p.mu.Lock()
		f.netID = id
		f.p.mu.Unlock()
		f.status()
		f.check(open)
	}
	change("", false)
	change("network-a", true)
	change("network-b", false)
	change("network-a", true)
	change("", false)
	port := f.p.port
	f.stop()
	f.start(port)
	f.check(false)
	change("network-a", true)
	change("network-b", false)
	f.allow(200)
	f.check(true)
	change("network-a", false)
	change("network-b", true)
	f.stop()
	f.auth = false
	f.start(port)
	f.check(false)
	f.p.mu.Lock()
	f.auth = true
	f.p.mu.Unlock()
	change("network-b", true)
}

func TestPhoneProbeRate(t *testing.T) {
	f := phoneTest(t)
	f.device("phone")
	f.allow(200)
	f.p.mu.Lock()
	original := f.p.network
	var checks atomic.Int32
	f.p.network = func() (phoneNetwork, error) { checks.Add(1); return original() }
	f.p.mu.Unlock()
	host := net.JoinHostPort("desk.local", strconv.Itoa(f.p.port))
	for i := 0; i < 24; i++ {
		f.request("GET", f.lan+"/api/session", "", "", host, nil, 403)
	}
	if checks.Load() != 0 {
		t.Fatal("anonymous requests triggered probes", checks.Load())
	}
	f.p.mu.Lock()
	f.p.tick(f.p.checked.Add(29 * time.Second))
	early := checks.Load()
	f.p.tick(f.p.checked.Add(30 * time.Second))
	due := checks.Load()
	f.p.address = func() string { return "" }
	f.netID = ""
	f.p.tick(time.Now())
	f.p.mu.Unlock()
	if early != 0 || due != 1 || checks.Load() != 2 {
		t.Fatalf("unexpected probe cadence %d %d %d", early, due, checks.Load())
	}
	f.check(false)

}
func TestPhoneHost(t *testing.T) {
	f := phoneTest(t)
	d := f.device("phone")
	f.allow(200)
	c := f.cookie(deviceSubject(currentOSUser(), d.ID))
	ip := net.JoinHostPort(net.IPv4(127, 0, 0, 1).String(), strconv.Itoa(f.p.port))
	for _, host := range []string{"wrong.example", "desk.local:1", ip + "0"} {
		f.request("GET", f.lan+"/api/session", "", "", host, c, 403)
	}
	for _, host := range []string{ip, net.JoinHostPort("desk.local", strconv.Itoa(f.p.port))} {
		f.request("GET", f.lan+"/api/session", "", "", host, c, 200)
		f.request("GET", f.lan+"/api/session", "", "", host, nil, 403)
		f.request("GET", f.lan+"/api/session", "", "", host, f.owner, 403)
		f.request("GET", f.lan+"/login", "", "", host, c, 403)
		for _, origin := range []string{"", "http://wrong.example"} {
			f.request("POST", f.lan+"/api/logout", "", origin, host, c, 403)
		}
	}
}
func TestPhoneDevices(t *testing.T) {
	f := phoneTest(t)
	d := f.device("one")
	var before phoneStatus
	if err := json.Unmarshal([]byte(f.status()), &before); err != nil {
		t.Fatal(err)
	}
	f.device("two")
	f.post("/api/phone", fmt.Sprintf(`{"enabled":true,"review":%q}`, before.Review), 409)
	f.check(false)
	if b := f.status(); !strings.Contains(b, "terminal") || !strings.Contains(b, "two") {
		t.Fatal("no grant review")
	}
	f.allow(200)
	f.check(true)
	f.post("/api/phone", fmt.Sprintf(`{"remove":%q}`, d.ID), 200)
	f.check(true)
	if strings.Contains(f.status(), d.ID) {
		t.Fatal("phone still listed")
	}
	f.post("/api/phone", `{"all":true}`, 200)
	f.check(false)
}
func TestPhoneOwner(t *testing.T) {
	f := phoneTest(t)
	f.request("GET", f.local.URL+"/", "", "", "", nil, 200)
	for _, path := range []string{"/api/phone", "/api/pair"} {
		for _, c := range []*http.Cookie{nil, f.cookie("other-user"), f.cookie(deviceSubject(currentOSUser(), "fake"))} {
			f.request("POST", f.local.URL+path, `{"enabled":true}`, f.local.URL, "", c, 403)
		}
		for _, origin := range []string{"", "null", "http://wrong.example", f.local.URL + "0"} {
			f.request("POST", f.local.URL+path, "{}", origin, "", f.owner, 403)
		}
		f.request("POST", f.local.URL+path, "{}", "http://wrong.example", "wrong.example", f.owner, 403)
	}
	wrong := strings.TrimPrefix(f.local.URL, "http://") + "0"
	f.request("POST", f.local.URL+"/api/phone", "{}", "http://"+wrong, wrong, f.owner, 403)
	req, _ := http.NewRequest("POST", f.local.URL+"/api/phone", strings.NewReader("{}"))
	req.AddCookie(f.owner)
	req.Header.Set("Origin", f.local.URL)
	req.Header.Set("X-Forwarded-Host", "desk.local")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatal("forwarded request admitted")
	}
	f.post("/api/phone", `{"enabled":true,"address":"any"}`, 400)
	f.post("/api/phone", `{"enabled":true}`, 409)
	f.check(false)
	f.allow(200)
	f.request("GET", f.local.URL+"/", "", "", "", nil, 200)
}
func TestPhoneCode(t *testing.T) {
	f := phoneTest(t)
	f.allow(200)
	raw := f.mint()
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery != "" || u.Fragment == "" {
		t.Fatal("ticket in request URL")
	}
	doc := f.request("GET", raw, "", "", "", nil, 200)
	if strings.Contains(doc, u.Fragment) || !strings.Contains(doc, "replaceState") {
		t.Fatal("ticket history")
	}
	for _, want := range []int{303, 403} {
		b := f.request("POST", u.Scheme+"://"+u.Host+u.Path, fmt.Sprintf(`{"ticket":%q}`, u.Fragment), "http://"+u.Host, "", nil, want)
		if strings.Contains(b, u.Fragment) {
			t.Fatal("echoed ticket")
		}
	}
}
func TestPhoneLegacy(t *testing.T) {
	TestPairSettingsE2EHTTPRoundTrip(t)
	if !strings.Contains(redeemURL("desk.local", 1234, "fixture"), "t=fixture") {
		t.Fatal("legacy ticket changed")
	}
}
func TestPhoneLifecycle(t *testing.T) {
	f := phoneTest(t)
	f.check(false)
	f.allow(200)
	f.check(false)
	f.mint()
	f.check(true)
	port := f.p.port
	f.stop()
	f.start(port)
	f.check(true)
	f.post("/api/phone", `{"enabled":false}`, 200)
	f.check(false)
	f.stop()
	f.start(port)
	f.check(false)
	f.allow(200)
	f.check(false)
	f.mint()
	if err := f.s.pairing.mutate(func(st *pairState) error {
		for i := range st.Tickets {
			st.Tickets[i].Expires = time.Now().Add(-time.Minute)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	f.status()
	f.check(false)
}
func TestPhoneFailure(t *testing.T) {
	f := phoneTest(t)
	port := f.p.port
	f.stop()
	if err := os.WriteFile(f.p.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	f.start(port)
	if !strings.Contains(f.status(), "Cannot read") {
		t.Fatal("missing error for corrupt preference")
	}
	f.check(false)
	f.p.mu.Lock()
	f.auth = false
	f.p.mu.Unlock()
	f.allow(409)
	f.check(false)
	f.p.mu.Lock()
	f.auth = true
	f.p.mu.Unlock()
	ln, err := net.Listen("tcp4", strings.TrimPrefix(f.lan, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	f.device("existing")
	f.allow(409)
	ln.Close()
	f.status()
	f.check(true)
	if err := os.WriteFile(f.s.pairing.path, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	f.status()
	f.check(false)
}

// Upgraded connections leave net/http's pool. Removing one phone must
// close its socket even if another device keeps the listener alive.
func TestPhoneUpgrades(t *testing.T) {
	f := phoneTest(t)
	d := f.device("one")
	f.device("two")
	f.p.mu.Lock()
	f.p.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		rw.WriteString("ready\n")
		rw.Flush()
		io.Copy(io.Discard, c)
	})
	f.p.mu.Unlock()
	f.allow(200)
	dial := func(d device) net.Conn {
		c, err := net.DialTimeout("tcp4", strings.TrimPrefix(f.lan, "http://"), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprintf(c, "GET /api/session HTTP/1.1\r\nHost: desk.local:%d\r\nCookie: %s\r\n\r\n", f.p.port, f.cookie(deviceSubject(currentOSUser(), d.ID)).String())
		b := make([]byte, 6)
		if _, err = io.ReadFull(c, b); err != nil || string(b) != "ready\n" {
			t.Fatal("upgrade failed", err)
		}
		return c
	}
	closed := func(c net.Conn) {
		t.Helper()
		c.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
			t.Fatal("upgraded socket stayed open")
		}
	}
	c := dial(d)
	f.post("/api/phone", fmt.Sprintf(`{"remove":%q}`, d.ID), 200)
	closed(c)
	f.check(true)
	c = dial(f.device("three"))
	f.post("/api/phone", `{"enabled":false}`, 200)
	closed(c)
	f.check(false)
}

func TestPhoneReplacement(t *testing.T) {
	for _, kind := range []string{"open", "unknown", "used", "messenger", "race"} {
		t.Run(kind, func(t *testing.T) {
			f := phoneTest(t)
			f.allow(200)
			store := f.s.pairing
			old, secret, err := store.issueTicket([]string{"meet"}, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, other, err := store.issueTicket([]string{"meet"}, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			id := old.ID
			type scan struct {
				phone device
				err   error
			}
			result := make(chan scan, 1)
			redeem := func() {
				d, e := store.redeem(secret, "test phone", "browser")
				result <- scan{d, e}
			}
			switch kind {
			case "unknown":
				id = "unknown"
			case "used":
				redeem()
			case "race":
				go redeem()
			case "messenger":
				peer, err := store.requestPeer("test", "sender")
				if err != nil {
					t.Fatal(err)
				}
				id = peer.Ticket
			}
			payload := fmt.Sprintf(`{"scope":["meet"],"replace_ticket_id":%q}`, id)
			f.request("POST", f.local.URL+"/api/pair", payload, f.local.URL, "", nil, 403)
			var reply struct{ Addresses []pairAddress }
			if err := json.Unmarshal([]byte(f.post("/api/pair", payload, 200)), &reply); err != nil || len(reply.Addresses) != 2 {
				t.Fatal("missing new code", err)
			}
			if kind != "used" && kind != "race" {
				redeem()
			}
			got := <-result
			if got.err == nil {
				if kind == "open" {
					t.Fatal("old ticket still works")
				}
				var state struct {
					Devices []struct {
						ID     string
						Ticket string `json:"ticket_id"`
					}
				}
				if err := json.Unmarshal([]byte(f.status()), &state); err != nil || len(state.Devices) != 1 || state.Devices[0].ID != got.phone.ID || state.Devices[0].Ticket != old.ID {
					t.Fatal("owner cannot identify scan")
				}
				c := f.cookie(deviceSubject(currentOSUser(), got.phone.ID))
				host := net.JoinHostPort("desk.local", strconv.Itoa(f.p.port))
				for _, path := range []string{"/api/session", "/api/phone"} {
					want := 200
					if path == "/api/phone" {
						want = 403
					}
					if strings.Contains(f.request("GET", f.lan+path, "", "", host, c, want), old.ID) {
						t.Fatal("phone saw redeemed ticket id")
					}
				}
			} else if (kind != "race" && kind != "open") || !errors.Is(got.err, errTicketStale) {
				t.Fatalf("unexpected refusal %v", got.err)
			}
			if kind == "messenger" {
				peer, err := store.requestPeer("test", "sender")
				if err != nil || peer.Ticket != id || !peer.Pending {
					t.Fatal("messenger code changed")
				}
			}
			u, err := url.Parse(reply.Addresses[1].URL)
			if err != nil {
				t.Fatal("invalid code")
			}
			for _, value := range []string{other, u.Fragment} {
				if _, err := store.redeem(value, "another", "browser"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
