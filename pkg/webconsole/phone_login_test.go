package webconsole

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func phoneGet(t *testing.T, f *phoneFixture, path, accept string, c *http.Cookie) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", f.lan+path, nil)
	req.Host = phoneHost(f)
	req.Header.Set("Accept", accept)
	if c != nil {
		req.AddCookie(c)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

// A refused phone page says what to do and where. It opens nothing: the status
// stays 403, and a script still gets the short text.
func TestPhoneRefusalSaysWhatToDo(t *testing.T) {
	f := phoneTest(t)
	d := f.device("phone")
	f.allow(200)
	c := f.cookie(deviceSubject(currentOSUser(), d.ID))

	code, ctype, body := phoneGet(t, f, "/login?next=%2Fsprint%2F%23needs", "text/html", c)
	if code != 403 || !strings.HasPrefix(ctype, "text/html") || !strings.Contains(body, "already connected") ||
		!strings.Contains(body, "on your computer") || !strings.Contains(body, `href="/`) {
		t.Errorf("sign-in on a connected phone: %d %s %s", code, ctype, body)
	}
	if strings.Contains(body, "password") {
		t.Error("a phone was offered a password form")
	}
	for name, cookie := range map[string]*http.Cookie{
		"no sign-in": nil, "owner cookie": f.owner, "unknown phone": f.cookie(deviceSubject(currentOSUser(), "gone"))} {
		code, ctype, body := phoneGet(t, f, "/today/", "text/html", cookie)
		if code != 403 || !strings.HasPrefix(ctype, "text/html") || !strings.Contains(body, "not connected") ||
			!strings.Contains(body, "Phone access") || !strings.Contains(body, "scan") || strings.Contains(body, "href") {
			t.Errorf("%s: %d %s %s", name, code, ctype, body)
		}
		if strings.Contains(body, currentOSUser()) || strings.Contains(body, "desk.local") {
			t.Errorf("%s: the page names the owner or the computer", name)
		}
	}
	if code, ctype, _ := phoneGet(t, f, "/api/session", "application/json", nil); code != 403 || strings.HasPrefix(ctype, "text/html") {
		t.Errorf("script refusal: %d %s", code, ctype)
	}
}

// A phone stays signed in for as long as its pairing promises, no longer.
func TestPhoneSignInLastsAsLongAsThePairing(t *testing.T) {
	f := phoneTest(t) // its console sign-ins last one hour
	f.allow(200)
	_, secret, err := f.s.pairing.issueTicket([]string{"meet"}, 24*time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.p.tick(time.Now())
	req, _ := http.NewRequest("POST", f.lan+pairRedeemPath, strings.NewReader(`{"ticket":"`+secret+`"}`))
	req.Host = phoneHost(f)
	req.Header.Set("Origin", "http://"+req.Host)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(resp.Cookies()) != 1 {
		t.Fatalf("pairing gave %d: no sign-in", resp.StatusCode)
	}
	parts := strings.Split(resp.Cookies()[0].Value, "|")
	var devices []device
	for _, d := range f.s.pairing.mustLoad(t).Devices {
		devices = append(devices, d)
	}
	if len(devices) != 1 {
		t.Fatalf("%d devices", len(devices))
	}
	if len(parts) != 5 || parts[0] != "v2" || parts[3] == "" {
		t.Fatal("expected a v2 sign-in with a session ID")
	}
	if want := devices[0].Expires.Unix(); parts[2] != itoa64(want) {
		t.Fatalf("the sign-in ends at %v, the pairing at %d", parts[2], want)
	}
	// The owner's own sign-in keeps its shorter life.
	own := strings.Split(f.owner.Value, "|")
	if own[2] >= parts[2] {
		t.Fatal("the owner's sign-in changed its life")
	}
}

func phoneHost(f *phoneFixture) string { return "127.0.0.1:" + strconv.Itoa(f.p.port) }

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }
