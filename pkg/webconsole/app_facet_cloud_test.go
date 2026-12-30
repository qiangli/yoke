// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/websession"
)

// A caller outpost vouches for (the hosted front, a vendor assistant's
// connector) reaches a console-hosted app-wide app as their relationship:
// the owner as owner, a member as member with groups (Sprint 824 S11).
func TestCloudStampedCallerReachesAppAsTheirFacet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	const secret = "test-sso-secret-key"
	const prefix = "/app/apps"
	if err := os.MkdirAll(filepath.Join(xdg, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"oauth2_email": "o@example.test", "service_sso": map[string]string{"apps": secret}})
	if err := os.WriteFile(filepath.Join(xdg, "matrix", "agent.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	source, _, _, _, _ := serverAppSource(t, home)
	r, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "shaped.json"),
		[]byte(`{"server": {"main": ".", "args": ["-addr", "$ADDR", "-data", "$DATA"], "data": "app"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Worktree()
	_, _ = wt.Add("shaped.json")
	if _, err := wt.Commit("app data", &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	p := serverPanel(source)
	h := newServerAppHarness(t, home, p)
	for _, tc := range []struct{ user, kind, circle, groups, want string }{
		{"o@example.test", "owner", "", "", "facet=owner "},
		{"m@example.test", "member", "company", "support", "facet=member "},
	} {
		req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
		for k, vs := range signedMemberHeaders(secret, prefix, tc.kind, tc.circle, tc.groups, tc.user) {
			req.Header[k] = vs
		}
		req.Header.Set("X-Periscope-User", tc.user)
		req.RemoteAddr = "127.0.0.1:5555" // outpost reaches the console over loopback
		w := httptest.NewRecorder()
		h.s.root.ServeHTTP(w, req)
		if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, tc.want) {
			t.Errorf("%s through the front: %d %q; want %q", tc.user, w.Code, got, tc.want)
		}
	}
}

// A public app admits strangers, but it must not forget who its owner is:
// the owner with positive proof (a vouched stamp, or a valid operator
// session cookie) keeps the owner facet, while a caller with no proof —
// a loopback peer included — stays anonymous.
func TestPublicAppKeepsOwnerFacet(t *testing.T) {
	h, secret, prefix := publicAppHarness(t)
	h.s.sessions = websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	tok, err := h.s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}

	// A loopback peer with no proof is a stranger, not the owner.
	req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	w := httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, "facet=anonymous ") {
		t.Errorf("proof-less loopback on a public app: %d %q; want facet=anonymous", w.Code, got)
	}

	// The owner with an operator session cookie keeps the owner facet.
	req = httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req.RemoteAddr = "127.0.0.1:5555"
	w = httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, "facet=owner ") {
		t.Errorf("session owner on a public app: %d %q; want facet=owner", w.Code, got)
	}

	// The owner vouched through the front keeps the owner facet.
	req = httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	for k, vs := range signedMemberHeaders(secret, prefix, "owner", "", "", "o@example.test") {
		req.Header[k] = vs
	}
	req.Header.Set("X-Periscope-User", "o@example.test")
	req.RemoteAddr = "127.0.0.1:5555"
	w = httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, "facet=owner ") {
		t.Errorf("vouched owner on a public app: %d %q; want facet=owner", w.Code, got)
	}

	// A stranger with no vouch is admitted, as anonymous.
	req = httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.Header.Set("X-Forwarded-Prefix", "/matrix/h/host/app/serverapp")
	req.RemoteAddr = "127.0.0.1:5555"
	w = httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, "facet=anonymous ") {
		t.Errorf("stranger on a public app: %d %q; want facet=anonymous", w.Code, got)
	}
}

// publicAppHarness builds the same public mount as
// TestPublicAppKeepsOwnerFacet for the proxy/stamp cases below.
func publicAppHarness(t *testing.T) (*serverAppHarness, string, string) {
	t.Helper()
	return appHarnessWithAuth(t, AuthPublic)
}

func customAppHarness(t *testing.T) (*serverAppHarness, string, string) {
	t.Helper()
	return appHarnessWithAuth(t, AuthCustom)
}

func appHarnessWithAuth(t *testing.T, auth string) (*serverAppHarness, string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	const secret = "test-sso-secret-key"
	const prefix = "/app/apps"
	if err := os.MkdirAll(filepath.Join(xdg, "matrix"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]any{"oauth2_email": "o@example.test", "service_sso": map[string]string{"apps": secret}})
	if err := os.WriteFile(filepath.Join(xdg, "matrix", "agent.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	source, _, _, _, _ := serverAppSource(t, home)
	r, err := gogit.PlainOpen(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "shaped.json"),
		[]byte(`{"server": {"main": ".", "args": ["-addr", "$ADDR", "-data", "$DATA"], "data": "app"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Worktree()
	_, _ = wt.Add("shaped.json")
	if _, err := wt.Commit("app data", &gogit.CommitOptions{Author: &object.Signature{Name: "t", Email: "t@example.test", When: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	p := serverPanel(source)
	p.Auth = auth
	return newServerAppHarness(t, home, p), secret, prefix
}

func serveFacet(h *serverAppHarness, req *http.Request) (int, string) {
	w := httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// On a public app a loopback address proves nothing: a stranger behind
// a plain proxy that adds no forwarded headers (Host becomes the upstream
// 127.0.0.1 address), or behind a raw TCP forward reached by public IP,
// stays anonymous — as does a direct loopback caller with no proof. Only
// positive proof (here the operator session cookie, carried through the
// same plain proxy) earns the owner facet. From Sirin's probe.
func TestPublicAppPlainProxyAndRawForwardStayAnonymous(t *testing.T) {
	h, _, _ := publicAppHarness(t)
	h.s.sessions = websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	tok, err := h.s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	console := httptest.NewServer(hostguard.Wrap(guardOptions(nil), h.s.root))
	defer console.Close()
	u, _ := url.Parse(console.URL)
	// nginx "location /serverapp/ { proxy_pass http://127.0.0.1:PORT; }"
	// with its defaults: Host becomes the upstream address, no
	// X-Forwarded-*, no Via, Connection: close.
	nginx := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(u)
		p.Out.Host = u.Host
		p.Out.Header.Set("Connection", "close")
	}})
	defer nginx.Close()
	facet := func(name, method, base, host, cookie string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+"/serverapp/", nil)
		if host != "" {
			req.Host = host
		}
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: cookie})
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		f := ""
		if i := strings.Index(string(b), "facet="); i >= 0 {
			f = strings.Fields(string(b)[i:])[0]
		}
		return res.StatusCode, f
	}
	for _, tc := range []struct{ name, method, base, host, want string }{
		{"on this computer, no proof", http.MethodGet, console.URL, "", "facet=anonymous"},
		{"plain nginx, GET", http.MethodGet, nginx.URL, "shop.example", "facet=anonymous"},
		{"plain nginx, POST without Origin", http.MethodPost, nginx.URL, "shop.example", "facet=anonymous"},
		{"raw forward, public IP in Host", http.MethodGet, console.URL, "203.0.113.5:8080", "facet=anonymous"},
	} {
		code, got := facet(tc.name, tc.method, tc.base, tc.host, "")
		if code != http.StatusOK || got != tc.want {
			t.Errorf("%s: %d %q; want %d %q", tc.name, code, got, http.StatusOK, tc.want)
		}
	}
	// Positive proof travels through the same plain proxy.
	if code, got := facet("owner session via plain nginx", http.MethodGet, nginx.URL, "shop.example", tok); code != http.StatusOK || got != "facet=owner" {
		t.Errorf("owner session via plain nginx: %d %q; want facet=owner", code, got)
	}
	// A foreign name is still refused at the door, before any facet.
	if code, _ := facet("raw forward, foreign name", http.MethodGet, console.URL, "shop.example", ""); code != http.StatusForbidden {
		t.Errorf("raw forward, foreign name: %d; want %d", code, http.StatusForbidden)
	}
}

// The custom tier is untouched by the public-app proof rule: the console
// sets no principal there at all (the app runs its own login), so even a
// vouched owner stamp, an operator session, or a loopback peer reaches a
// custom app as anonymous — exactly as before the public gate learned to
// keep a proven principal.
func TestCustomAppGetsNoPrincipal(t *testing.T) {
	h, secret, prefix := customAppHarness(t)
	h.s.sessions = websession.NewStore(time.Hour, []byte("test-key-test-key-test-key-32byt"))
	tok, err := h.s.sessions.Mint(currentOSUser())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	for k, vs := range signedMemberHeaders(secret, prefix, "owner", "", "", "o@example.test") {
		req.Header[k] = vs
	}
	req.RemoteAddr = "127.0.0.1:5555"
	if code, body := serveFacet(h, req); code != http.StatusOK || !strings.Contains(body, "facet=anonymous ") {
		t.Errorf("vouched owner on a custom app: %d %q; want facet=anonymous", code, body)
	}
	req = httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookie, Value: tok})
	req.RemoteAddr = "127.0.0.1:5555"
	if code, body := serveFacet(h, req); code != http.StatusOK || !strings.Contains(body, "facet=anonymous ") {
		t.Errorf("session owner on a custom app: %d %q; want facet=anonymous", code, body)
	}
	req = httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	if code, body := serveFacet(h, req); code != http.StatusOK || !strings.Contains(body, "facet=anonymous ") {
		t.Errorf("loopback on a custom app: %d %q; want facet=anonymous", code, body)
	}
}

// The principal on a public mount comes from the signed stamp only: the
// relationship signature covers Remote-User (coopauth.VerifyRelationship),
// never Remote-Email, so a foreign Remote-Email beside a member's stamp
// must not lift the caller to the owner — the member stays a member. A
// Remote-User changed after signing fails the signature and is anonymous.
func TestPublicAppStampIgnoresUnsignedIdentity(t *testing.T) {
	h, secret, prefix := publicAppHarness(t)
	member := func(mutate func(http.Header)) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
		for k, vs := range signedMemberHeaders(secret, prefix, "member", "company", "support", "m@example.test") {
			req.Header[k] = vs
		}
		if mutate != nil {
			mutate(req.Header)
		}
		req.RemoteAddr = "127.0.0.1:5555"
		return req
	}
	code, body := serveFacet(h, member(func(hdr http.Header) { hdr.Set("Remote-Email", "o@example.test") }))
	if code != http.StatusOK || !strings.Contains(body, "facet=member ") || strings.Contains(body, "facet=owner ") {
		t.Errorf("member stamp with foreign Remote-Email: %d %q; want facet=member", code, body)
	}
	code, body = serveFacet(h, member(func(hdr http.Header) { hdr.Set("Remote-User", "o@example.test") }))
	if code != http.StatusOK || !strings.Contains(body, "facet=anonymous ") {
		t.Errorf("member stamp with tampered Remote-User: %d %q; want facet=anonymous", code, body)
	}
	// The untouched member stamp keeps working.
	code, body = serveFacet(h, member(nil))
	if code != http.StatusOK || !strings.Contains(body, "facet=member ") {
		t.Errorf("member stamp: %d %q; want facet=member", code, body)
	}
}

func TestHostOwnerPrincipalIsTheServedOwnerLine(t *testing.T) {
	a := &shapedApp{}
	if got, want := HostOwnerPrincipal(), a.ownerPrincipal(); got != want {
		t.Fatalf("HostOwnerPrincipal = %q, want the line ownerPrincipal serves %q", got, want)
	}
}
