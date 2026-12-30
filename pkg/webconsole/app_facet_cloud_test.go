// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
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
// the owner (loopback, or vouched through the front) keeps the owner facet,
// while a stranger with no vouch stays anonymous.
func TestPublicAppKeepsOwnerFacet(t *testing.T) {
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
	p.Auth = AuthPublic
	h := newServerAppHarness(t, home, p)

	// The owner on their own machine keeps the owner facet.
	req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	w := httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	if got := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(got, "facet=owner ") {
		t.Errorf("loopback owner on a public app: %d %q; want facet=owner", w.Code, got)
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
	p.Auth = AuthPublic
	return newServerAppHarness(t, home, p), secret, prefix
}

func serveFacet(h *serverAppHarness, req *http.Request) (int, string) {
	w := httptest.NewRecorder()
	h.s.root.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// A loopback peer that shows any sign of a proxy is not the owner: people
// put public apps behind other tunnels, which also connect from 127.0.0.1,
// and a stranger behind one must stay anonymous on a public mount.
func TestPublicAppLoopbackWithProxySignIsAnonymous(t *testing.T) {
	h, _, _ := publicAppHarness(t)
	for _, hdr := range []string{
		"X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "X-Real-IP",
		"Via", "Cf-Connecting-IP", "Cf-Ray", "Tailscale-User-Login",
		"X-Tailscale-User-Login", "True-Client-IP",
	} {
		req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
		req.Header.Set(hdr, "stranger")
		req.RemoteAddr = "127.0.0.1:5555"
		code, body := serveFacet(h, req)
		if code != http.StatusOK || !strings.Contains(body, "facet=anonymous ") {
			t.Errorf("loopback with %s: %d %q; want facet=anonymous", hdr, code, body)
		}
	}
	// No proxy sign at all: the owner on their own machine keeps working.
	req := httptest.NewRequest(http.MethodGet, "/serverapp/", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	code, body := serveFacet(h, req)
	if code != http.StatusOK || !strings.Contains(body, "facet=owner ") {
		t.Errorf("plain loopback: %d %q; want facet=owner", code, body)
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
