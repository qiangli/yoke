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

func TestHostOwnerPrincipalIsTheServedOwnerLine(t *testing.T) {
	a := &shapedApp{}
	if got, want := HostOwnerPrincipal(), a.ownerPrincipal(); got != want {
		t.Fatalf("HostOwnerPrincipal = %q, want the line ownerPrincipal serves %q", got, want)
	}
}
