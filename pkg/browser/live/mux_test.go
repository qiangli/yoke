package live

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// fakeProfile plays one installed copy of the extension: it dials path on
// the hub, says who it is, and answers every call with its own name as the
// title, so a test can see which copy a call reached.
type fakeProfile struct {
	conn    *websocket.Conn
	profile chan int // the number the hub told this copy
	closed  chan int // the close code, when the hub ends the connection
}

func dialProfile(t *testing.T, port int, path, browser, instance string) *fakeProfile {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial("ws://127.0.0.1:"+itoa(port)+path, nil)
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { conn.Close() })
	f := &fakeProfile{conn: conn, profile: make(chan int, 4), closed: make(chan int, 1)}
	hello, _ := json.Marshal(wsResponse{Method: "_hello", Result: mustJSON(extHello{
		Version: EmbeddedVersion(), Methods: []string{"navigate"}, Instance: instance, Browser: browser,
	})})
	if err := conn.WriteMessage(websocket.TextMessage, hello); err != nil {
		t.Fatal(err)
	}
	name := browser + "/" + instance
	go func() {
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				code := 0
				if ce, ok := err.(*websocket.CloseError); ok {
					code = ce.Code
				}
				f.closed <- code
				return
			}
			var req wsRequest
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			if req.Method == "_profile" {
				n, _ := req.Params["profile"].(float64)
				f.profile <- int(n)
				continue
			}
			if req.ID == 0 {
				continue
			}
			resp, _ := json.Marshal(wsResponse{ID: req.ID, Result: mustJSON(extResult{URL: "https://example.test/", Title: name})})
			_ = conn.WriteMessage(websocket.TextMessage, resp)
		}
	}()
	return f
}

func (f *fakeProfile) number(t *testing.T) int {
	t.Helper()
	select {
	case n := <-f.profile:
		return n
	case <-time.After(3 * time.Second):
		t.Fatal("the hub never told the copy its profile number")
		return 0
	}
}

// reach sends one call for target through the hub and returns the title
// the answering copy gave, or the hub's error.
func reach(t *testing.T, port int, target Target) (title, errText string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"method": "navigate", "params": map[string]any{"url": "https://example.test/"}})
	resp, err := http.Post(hubURL(port, "/dispatch", target.norm()), "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Result extResult `json:"result"`
		Error  string    `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("dispatch answer %q: %v", raw, err)
	}
	return out.Result.Title, out.Error
}

func startMuxHub(t *testing.T) (*hub, int) {
	t.Helper()
	port := freePort(t)
	h := newHub(port)
	if err := h.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.stop(context.Background()) })
	waitHealthy(t, port)
	return h, port
}

func waitConnected(t *testing.T, port int, want int) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		list, _ := HubProfiles(context.Background(), port)
		n := 0
		for _, p := range list {
			if p.Connected {
				n++
			}
		}
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub proxies %d connected profiles, want %d: %+v", n, want, list)
		}
	}
}

// One hub, one port: two Chrome profiles, an Edge profile and an older
// extension on /ws all stay connected, and a call reaches exactly the
// profile it names.
func TestHubProxiesEveryBrowserProfile(t *testing.T) {
	isolateGate(t)
	_, port := startMuxHub(t)

	c1 := dialProfile(t, port, "/mux", "chrome", "aaa")
	c2 := dialProfile(t, port, "/mux", "chrome", "bbb")
	e1 := dialProfile(t, port, "/mux", "edge", "ccc")
	if a, b, c := c1.number(t), c2.number(t), e1.number(t); a != 1 || b != 2 || c != 1 {
		t.Fatalf("profile numbers = chrome %d, chrome %d, edge %d; want 1, 2, 1", a, b, c)
	}
	waitConnected(t, port, 3)

	for _, c := range []struct {
		target Target
		want   string
	}{
		{Target{Browser: "chrome", Profile: 1}, "chrome/aaa"},
		{Target{Profile: 2}, "chrome/bbb"},
		{Target{Browser: "edge"}, "edge/ccc"},
		{Target{}, "chrome/aaa"}, // no name: Chrome's first profile
	} {
		if got, errText := reach(t, port, c.target); got != c.want {
			t.Errorf("call for %+v reached %q (error %q), want %q", c.target, got, errText, c.want)
		}
	}

	// A profile that never connected: the error names it, what is known
	// and what to do.
	_, errText := reach(t, port, Target{Browser: "edge", Profile: 3})
	for _, want := range []string{"edge profile 3 has never connected", "chrome profile 2", "bashy browser --browser chrome --profile 2", "add the bashy live extension"} {
		if !strings.Contains(errText, want) {
			t.Errorf("unknown-profile error = %q, want it to contain %q", errText, want)
		}
	}

	// An extension that predates /mux connects on /ws beside them; with
	// no name a call goes to it, as it always did.
	old := dialProfile(t, port, "/ws", "", "")
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if got, _ := reach(t, port, Target{}); got == "/" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a call with no name never reached the /ws extension")
		}
	}
	if got, _ := reach(t, port, Target{Profile: 2}); got != "chrome/bbb" {
		t.Errorf("with a /ws extension connected, chrome profile 2 reached %q", got)
	}
	select {
	case code := <-old.closed:
		t.Fatalf("the /ws extension was closed (%d) by the proxied profiles", code)
	default:
	}
}

// A profile keeps its number: across its own reconnects, and across a hub
// restart, whichever profile connects first afterwards.
func TestProfileNumbersStay(t *testing.T) {
	isolateGate(t)
	h, port := startMuxHub(t)
	a := dialProfile(t, port, "/mux", "chrome", "aaa")
	b := dialProfile(t, port, "/mux", "chrome", "bbb")
	if x, y := a.number(t), b.number(t); x != 1 || y != 2 {
		t.Fatalf("numbers = %d, %d; want 1, 2", x, y)
	}
	// The same copy dials again (its worker restarted): the old socket is
	// replaced, not refused, and the number is the same.
	b2 := dialProfile(t, port, "/mux", "chrome", "bbb")
	if n := b2.number(t); n != 2 {
		t.Fatalf("after a redial the copy is profile %d, want 2", n)
	}
	select {
	case code := <-b.closed:
		if code != CloseTakenOver {
			t.Errorf("replaced socket closed with %d, want %d", code, CloseTakenOver)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the copy's old socket was never closed")
	}
	if got, _ := reach(t, port, Target{Profile: 2}); got != "chrome/bbb" {
		t.Errorf("chrome profile 2 reached %q after the redial", got)
	}

	_ = h.stop(context.Background())
	_, port2 := startMuxHub(t)
	late := dialProfile(t, port2, "/mux", "chrome", "bbb") // the second profile connects first
	if n := late.number(t); n != 2 {
		t.Fatalf("after a hub restart the copy is profile %d, want 2", n)
	}
	fresh := dialProfile(t, port2, "/mux", "chrome", "zzz")
	if n := fresh.number(t); n != 3 {
		t.Fatalf("a new copy got profile %d, want 3 (1 and 2 are taken)", n)
	}
}

// Pausing the hub turns every proxied profile off, and a paused hub
// refuses /mux; a copy that names no instance is refused with the fix.
func TestMuxFollowsTheGateAndNeedsAnInstance(t *testing.T) {
	isolateGate(t)
	_, port := startMuxHub(t)
	a := dialProfile(t, port, "/mux", "edge", "aaa")
	a.number(t)
	if _, err := SetGate(context.Background(), port, true, "test"); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-a.closed:
		if code != CloseHubPaused {
			t.Errorf("paused: profile closed with %d, want %d", code, CloseHubPaused)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pausing the hub left a proxied profile connected")
	}
	b := dialProfile(t, port, "/mux", "edge", "aaa")
	if code := <-b.closed; code != CloseHubPaused {
		t.Errorf("a paused hub closed /mux with %d, want %d", code, CloseHubPaused)
	}
	if _, err := SetGate(context.Background(), port, false, "test"); err != nil {
		t.Fatal(err)
	}
	none := dialProfile(t, port, "/mux", "edge", "")
	if code := <-none.closed; code != CloseNoInstance {
		t.Errorf("a copy naming no instance closed with %d, want %d", code, CloseNoInstance)
	}
}

// Route sends a call to the proxying hub for a profile it knows, and a
// browser's first profile it does not know to that browser's own port.
func TestRoute(t *testing.T) {
	isolateGate(t)
	_, port := startMuxHub(t)
	dialProfile(t, port, "/mux", "edge", "aaa").number(t)
	ctx := context.Background()

	if p, tg, err := Route(ctx, port, Target{Browser: "edge"}); err != nil || p != port || tg != (Target{Browser: "edge", Profile: 1}) {
		t.Errorf("Route(edge) = %d, %+v, %v; want the proxying hub and edge profile 1", p, tg, err)
	}
	if p, tg, err := Route(ctx, port, Target{Browser: "brave"}); err != nil || p != BrowserPort("brave") || !tg.IsZero() {
		t.Errorf("Route(brave, unknown to the hub) = %d, %+v, %v; want brave's own port and no name", p, tg, err)
	}
	if p, tg, err := Route(ctx, port, Target{Browser: "edge", Profile: 2}); err != nil || p != port || tg.Profile != 2 {
		t.Errorf("Route(edge 2) = %d, %+v, %v; want the proxying hub (which then says it never connected)", p, tg, err)
	}
	if p, tg, err := Route(ctx, port, Target{}); err != nil || p != port || !tg.IsZero() {
		t.Errorf("Route(no name) = %d, %+v, %v", p, tg, err)
	}
	if _, _, err := Route(ctx, port, Target{Browser: "opera"}); err == nil {
		t.Error("Route(opera): want an error")
	}
	// No hub (or an older one) on the main port.
	dead := freePort(t)
	if p, tg, err := Route(ctx, dead, Target{Browser: "edge"}); err != nil || p != BrowserPort("edge") || !tg.IsZero() {
		t.Errorf("Route(edge, no proxying hub) = %d, %+v, %v; want edge's own port", p, tg, err)
	}
	if _, _, err := Route(ctx, dead, Target{Profile: 2}); err == nil || !strings.Contains(err.Error(), "bashy browser hub") {
		t.Errorf("Route(profile 2, no proxying hub) error = %v; want the command that starts one", err)
	}
}

// A call that names no profile waits on the same profile when that one is
// gone for a moment (its worker restarting); it is not sent elsewhere.
func TestDefaultStaysWithItsProfile(t *testing.T) {
	isolateGate(t)
	h, port := startMuxHub(t)
	e := dialProfile(t, port, "/mux", "edge", "eee")
	e.number(t)
	waitConnected(t, port, 1)
	if got, _ := reach(t, port, Target{}); got != "edge/eee" {
		t.Fatalf("the only connected profile was not the default: reached %q", got)
	}
	e.conn.Close()
	waitConnected(t, port, 0)
	got, err := h.pickTarget(Target{})
	if err != nil || got.who() != "edge profile 1" {
		t.Fatalf("with the default profile gone for a moment the default is %q (%v), want edge profile 1", got.who(), err)
	}
	// A Chrome profile arriving later does not take the default from a
	// connected one.
	e2 := dialProfile(t, port, "/mux", "edge", "eee")
	e2.number(t)
	dialProfile(t, port, "/mux", "chrome", "ccc").number(t)
	waitConnected(t, port, 2)
	if got, _ := reach(t, port, Target{}); got != "edge/eee" {
		t.Errorf("a later profile took the default: reached %q", got)
	}
}

// A machine with no Chrome still has a default: the lowest connected
// profile of the browser it does have.
func TestDefaultWithoutChrome(t *testing.T) {
	isolateGate(t)
	_, port := startMuxHub(t)
	dialProfile(t, port, "/mux", "edge", "e1").number(t)
	dialProfile(t, port, "/mux", "edge", "e2").number(t)
	waitConnected(t, port, 2)
	if got, errText := reach(t, port, Target{}); got != "edge/e1" {
		t.Fatalf("two Edge profiles and no Chrome: a call with no name reached %q (%s), want edge/e1", got, errText)
	}
}

// The hub's listing marks the profile a call that names none reaches.
func TestHubsMarksTheDefault(t *testing.T) {
	isolateGate(t)
	_, port := startMuxHub(t)
	dialProfile(t, port, "/mux", "edge", "e1").number(t)
	dialProfile(t, port, "/mux", "chrome", "c1").number(t)
	waitConnected(t, port, 2)
	list, ok := HubProfiles(context.Background(), port)
	if !ok {
		t.Fatal("no /hubs")
	}
	var marked []string
	for _, p := range list {
		if p.Default {
			marked = append(marked, Target{Browser: p.Browser, Profile: p.Profile}.String())
		}
	}
	reached, _ := reach(t, port, Target{})
	if len(marked) != 1 || !strings.HasPrefix(reached, strings.Fields(marked[0])[0]+"/") {
		t.Fatalf("default marked %v, a call with no name reached %q", marked, reached)
	}
}
