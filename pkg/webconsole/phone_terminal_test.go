//go:build !windows

package webconsole

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestPhoneTerminalGate(t *testing.T) {
	t.Run("socket", testPhoneSocket)
	f := phoneTest(t)
	for _, scope := range [][]string{nil, {"today"}, {"today:terminal"}, {"today", "team", "terminal"}, {"today", "today:terminal:extra"}, {"today", "today:terminal"}} {
		want := slices.Contains(scope, "today") && slices.Contains(scope, "today:terminal")
		if f.s.scopeAllows(scope, "/api/today/terminal") != want {
			t.Errorf("terminal with %q: want %t", scope, want)
		}
	}
	for _, path := range []string{"/today/", "/api/today/chat/messages", "/term/ws"} {
		if f.s.scopeAllows([]string{"today:terminal"}, path) {
			t.Errorf("terminal permission alone admitted %s", path)
		}
	}
	ticket, _, err := f.s.pairing.issueTicket([]string{"today"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ticket.Scope, "today:terminal") || f.s.scopeAllows(ticket.Scope, "/term/ws") {
		t.Errorf("new Today code should grant only the attached terminal, got %q", ticket.Scope)
	}
}

func TestPhoneTerminalPolicy(t *testing.T) {
	t.Run("races", testTerminalRaces)
	t.Run("withdraw", testTerminalWithdrawal)
	f := phoneTest(t)
	if !strings.Contains(f.status(), `"terminal":true`) {
		t.Error("new phone policy should default on")
	}
	f.post("/api/phone", `{"terminal":false}`, 200)
	f.stop()
	f.start(f.p.port)
	if !strings.Contains(f.status(), `"terminal":false`) {
		t.Fatal("lost off policy")
	}
	f.post("/api/phone", `{"terminal":true}`, 200)
	f.stop()
	if err := os.WriteFile(f.p.path+".terminal", []byte("null"), 0600); err != nil {
		t.Fatal(err)
	}
	f.start(f.p.port)
	if state := f.status(); !strings.Contains(state, `"terminal":false`) || !strings.Contains(state, "repair") {
		t.Fatal(state)
	}
}

func terminalPhone(t *testing.T, f *phoneFixture) (device, *http.Cookie) {
	_, secret, err := f.s.pairing.issueTicket([]string{"today"}, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	d, err := f.s.pairing.redeem(secret, "Orchid Phone", "test")
	if err != nil {
		t.Fatal(err)
	}
	f.allow(200)
	return d, f.cookie(deviceSubject(currentOSUser(), d.ID))
}
func testPhoneSocket(t *testing.T) {
	pt := newPTYSuite(t)
	f := phoneTest(t)
	d, cookie := terminalPhone(t, f)
	base := fmt.Sprintf("http://127.0.0.1:%d", f.p.port)
	path := "/api/today/terminal?key=" + pt.key
	phone := *pt
	phone.url = "ws" + strings.TrimPrefix(base, "http") + path
	phone.headers = http.Header{"Cookie": {cookie.String()}, "Origin": {base}}
	for _, bad := range []string{"Origin", "Duplicate", "Cookie", "Forwarded", "X-Forwarded-Host", "Host"} {
		hdr := phone.headers.Clone()
		switch bad {
		case "Cookie":
			hdr.Set("Cookie", f.owner.String())
		case "Origin":
			hdr.Del("Origin")
		case "Duplicate":
			hdr.Add("Origin", base)
		default:
			hdr.Set(bad, "foreign.invalid")
		}
		phone.reject(phone.url, hdr)
	}
	desk := *pt
	desk.url = "ws" + strings.TrimPrefix(f.local.URL, "http") + path
	desk.headers = http.Header{"Cookie": {f.owner.String()}, "Origin": {f.local.URL}}
	spoof := desk.headers.Clone()
	spoof.Set("Cookie", cookie.String())
	spoof.Set("Test-Phone", "true")
	desk.reject(desk.url, spoof)
	a := phone.dial()
	a.WriteMessage(websocket.BinaryMessage, []byte("ignored\r"))
	phone.control(a, "take", "held")
	b := desk.dial()
	if !strings.Contains(desk.expect(b, "watch"), d.Name) {
		t.Fatal("missing phone holder name")
	}
	desk.control(b, "take", "held")
	phone.expect(a, "watch")
	phone.control(a, "take", "refused")
	desk.control(b, "release", "watch")
	phone.control(a, "take", "held")
	if !strings.Contains(desk.expect(b, "watch"), d.Name) {
		t.Fatal("second take did not identify holder")
	}
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":false}`, d.ID), 200)
	phone.expect(a, "closed")
	phone.reject(phone.url, phone.headers)
	desk.expect(b, "watch")
	desk.control(b, "take", "held")
	desk.control(b, "release", "watch")
	f.post("/api/phone", fmt.Sprintf(`{"device":%q,"terminal":true}`, d.ID), 200)
	restored, _ := f.s.pairing.mustLoad(t).findDevice(d.ID, time.Now())
	if !restored.Expires.Equal(d.Expires) || !slices.Equal(restored.Scope, d.Scope) {
		t.Fatalf("changed pass %v %v", d, restored)
	}
	a = phone.dial()
	f.post("/api/phone", `{"terminal":false}`, 200)
	phone.expect(a, "closed")
	phone.reject(phone.url, phone.headers)
	if pt.input() != "" {
		t.Fatal("watch mode typed into PTY")
	}
}

func testTerminalWithdrawal(t *testing.T) {
	for _, why := range []string{"signout", "external", "expires", "network", "heartbeat"} {
		t.Run(why, func(t *testing.T) {
			pt := newPTYSuite(t)
			f := phoneTest(t)
			d, cookie := terminalPhone(t, f)
			base := fmt.Sprintf("http://127.0.0.1:%d", f.p.port)
			phone := *pt
			phone.url = "ws" + strings.TrimPrefix(base, "http") + "/api/today/terminal?key=" + pt.key
			phone.headers = http.Header{"Cookie": {cookie.String()}, "Origin": {base}}
			ws := phone.dial()
			phone.control(ws, "take", "held")
			switch why {
			case "signout":
				f.s.sessions.Revoke(cookie.Value)
			case "external":
				if ok, err := newPairStore(f.s.pairing.path).revoke(d.ID); err != nil || !ok {
					t.Fatal(err)
				}
			case "expires":
				if err := f.s.pairing.mutate(func(st *pairState) error { st.Devices[0].Expires = time.Now().Add(-time.Minute); return nil }); err != nil {
					t.Fatal(err)
				}
			case "network":
				f.p.mu.Lock()
				f.p.suspend("suspended")
				f.p.mu.Unlock()
			case "heartbeat":
				ws.SetPingHandler(func(string) error { return nil })
				ws.SetReadDeadline(time.Now().Add(17 * time.Second))
				start := time.Now()
				for {
					_, _, err := ws.ReadMessage()
					if err != nil {
						break
					}
				}
				if elapsed := time.Since(start); elapsed < 14*time.Second || elapsed > 16*time.Second {
					t.Fatal(elapsed)
				}
			}
			if why != "heartbeat" {
				phone.expect(ws, "closed")
			}
			viewerWait(t, "keyboard retained after "+why, func() bool { _, held := f.s.viewers.phones.Load(pt.key); return !held })
		})
	}
}

func testTerminalRaces(t *testing.T) {
	pt := newPTYSuite(t)
	f := phoneTest(t)
	d, cookie := terminalPhone(t, f)
	base := fmt.Sprintf("http://127.0.0.1:%d", f.p.port)
	phone := *pt
	phone.url = "ws" + strings.TrimPrefix(base, "http") + "/api/today/terminal?key=" + pt.key
	phone.headers = http.Header{"Cookie": {cookie.String()}, "Origin": {base}}
	f.request("POST", base+"/api/phone", `{"terminal":true}`, base, "", cookie, 403)
	f.request("POST", f.local.URL+"/api/phone", `{"terminal":true}`, f.local.URL, "", cookie, 403)
	for _, step := range []string{"upgrade", "take"} {
		var v *websocket.Conn
		if step == "take" {
			v = phone.dial()
		}
		done := make(chan *websocket.Conn, 1)
		go func() {
			if step == "upgrade" {
				ws, r, _ := websocket.DefaultDialer.Dial(phone.url, phone.headers)
				if r != nil && r.Body != nil {
					r.Body.Close()
				}
				done <- ws
			} else {
				v.WriteJSON(map[string]string{"type": "take"})
				done <- v
			}
		}()
		f.post("/api/phone", `{"terminal":false}`, 200)
		if ws := <-done; ws != nil {
			ws.SetReadDeadline(time.Now().Add(time.Second))
			for {
				_, _, err := ws.ReadMessage()
				if err != nil {
					if n, ok := err.(net.Error); ok && n.Timeout() {
						t.Fatal("viewer survived", step)
					}
					break
				}
			}
			ws.Close()
		}
		viewerWait(t, "holder survived", func() bool { _, held := f.s.viewers.phones.Load(pt.key); return !held })
		f.post("/api/phone", `{"terminal":true}`, 200)
	}
	other := newPairStore(f.s.pairing.path)
	removed := make(chan error, 1)
	go func() { _, err := other.revoke(d.ID); removed <- err }()
	f.p.mu.Lock()
	_ = f.p.setTerminal(d.ID, true)
	f.p.mu.Unlock()
	if err := <-removed; err != nil {
		t.Fatal(err)
	}
	if _, live := f.s.pairing.mustLoad(t).findDevice(d.ID, time.Now()); live {
		t.Fatal("grant revived a removed phone")
	}
}
