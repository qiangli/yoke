package webconsole

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/hostauth"
	"github.com/qiangli/yoke/pkg/meet"
)

// The Steward window's door (Sprint 975): the sign-in page and what it loads
// answer with no credential, and the owner's sign-in opens the window without
// a link. The server is the one `meet serve` listens, on a private bashy home.
func TestStewardWindowSignInOpensTheDoor(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	var signed *server
	oldDashboard := meet.StewardDashboard
	meet.StewardDashboard = func(ctx context.Context) http.Handler {
		signed = stewardDashboardServer(ctx)
		signed.auth = hostauth.StubAuth{Want: map[string]string{currentOSUser(): "test-password"}}
		signed.boards.board, signed.boards.at = fakeBoard(t), time.Now()
		return signed.stewardHandler()
	}
	t.Cleanup(func() { meet.StewardDashboard = oldDashboard })
	door, handler, err := meet.NewStandaloneServer(t.Context(), meet.MountOptions{})
	if err != nil {
		t.Fatalf("standalone server: %v", err)
	}
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	t.Cleanup(door.Close)
	if err := door.Announce(ts.Listener.Addr().(*net.TCPAddr).Port); err != nil {
		t.Fatalf("announce: %v", err)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// The sign-in page and its two scripts answer with no credential.
	resp, err := client.Get(ts.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(page), "api/login") || len(resp.Cookies()) != 0 {
		t.Errorf("sign-in page: %d, %d cookies", resp.StatusCode, len(resp.Cookies()))
	}
	for _, script := range []string{"/_shape/page.js", "/_shape/genie.js"} {
		resp, err := client.Get(ts.URL + script)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden {
			t.Errorf("the sign-in page's %s is refused", script)
		}
	}

	// A wrong password opens nothing.
	form := url.Values{"user": {currentOSUser()}, "password": {"wrong"}}
	resp, err = client.PostForm(ts.URL+"/api/login", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == meet.StewardCookie {
			t.Errorf("a wrong password set %s", meet.StewardCookie)
		}
	}

	// The owner's sign-in lands on the app and opens the door.
	form.Set("password", "test-password")
	resp, err = client.PostForm(ts.URL+"/api/login", form)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/?app=steward" {
		t.Fatalf("sign-in: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	var window *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == meet.StewardCookie {
			window = c
		}
	}
	if window == nil {
		t.Fatalf("the sign-in set no %s cookie (set: %v)", meet.StewardCookie, resp.Header.Values("Set-Cookie"))
	}
	if !window.HttpOnly || window.SameSite != http.SameSiteStrictMode || window.Path != "/" {
		t.Errorf("the sign-in's window cookie %+v", window)
	}
	// Only that cookie, no link and no session of its own: the door is open.
	for _, path := range []string{"/", "/api/sprint", "/api/rooms"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.AddCookie(&http.Cookie{Name: meet.StewardCookie, Value: window.Value})
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("after the sign-in, %s: %d", path, resp.StatusCode)
		}
	}
	if signed.sessions == nil {
		t.Error("the sign-in minted no session")
	}
}
