package weave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// An identity-only paired host's agent shell has no $CLOUDBOX_TOKEN (it cannot
// render `secret env`); the session token then comes from the host's
// secrets.map binding, and the environment still wins when it is set.
func TestSessionTokenResolvesThroughTheSecretsBinding(t *testing.T) {
	prev := boundSessionToken
	t.Cleanup(func() { boundSessionToken = prev })
	var asked string
	boundSessionToken = func(name string) (string, bool) {
		asked = name
		return "bound-session-token", true
	}

	t.Setenv("CLOUDBOX_TOKEN", "")
	_, token, err := resolveSessionCredentials(nil)
	if err != nil || token != "bound-session-token" || asked != "CLOUDBOX_TOKEN" {
		t.Fatalf("unset env: token=%q err=%v asked=%q", token, err, asked)
	}

	asked = ""
	_, token, err = resolveSessionCredentials(&SessionPointer{TokenRef: "MY_SESSION_TOKEN"})
	if err != nil || token != "bound-session-token" || asked != "MY_SESSION_TOKEN" {
		t.Fatalf("pointer ref: token=%q err=%v asked=%q", token, err, asked)
	}

	asked = ""
	t.Setenv("CLOUDBOX_TOKEN", "env-token")
	_, token, err = resolveSessionCredentials(nil)
	if err != nil || token != "env-token" || asked != "" {
		t.Fatalf("env set: token=%q err=%v asked=%q (the binding must not be consulted)", token, err, asked)
	}
}

// A satellite-attached host: the session base is the master portal, never the
// attached satellite (whose endpoint CoordinationBase returns). The master
// signs the session token; a satellite answers 401 "token signature is
// invalid" (todo 75dd5360). An explicit pointer base still wins.
func TestSessionBaseIsTheMasterOnASatelliteAttachedHost(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("BASHY_CLOUDBOX_URL", "")
	t.Setenv("CLOUDBOX_TOKEN", "account-token")
	dir := filepath.Join(cfg, "outpost")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	agent := `{"cloudbox":{"portal_url":"https://master.example","host":"h1","token":"host-token","owner_email":"o@example.test"},` +
		`"attachments":[{"endpoint":"https://sat.example","token":"sat-host-token"}]}`
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(agent), 0o600); err != nil {
		t.Fatal(err)
	}
	base, token, err := resolveSessionCredentials(nil)
	if err != nil || base != "https://master.example" || token != "account-token" {
		t.Fatalf("attached host: base=%q token=%q err=%v (want the master and the account token)", base, token, err)
	}
	base, _, err = resolveSessionCredentials(&SessionPointer{CloudboxBase: "https://pinned.example"})
	if err != nil || base != "https://pinned.example" {
		t.Fatalf("pinned pointer: base=%q err=%v", base, err)
	}
}

// The refusal names the server and what to run next (todo 2497342e22c1).
func TestSessionUnauthorizedNamesServerAndNextStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"unauthorized","error":"invalid token"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	err := (&httpSessionClient{BaseURL: srv.URL, Token: "t"}).RevokeShare(context.Background(), "x", "y")
	if err == nil || !strings.Contains(err.Error(), srv.URL) || !strings.Contains(err.Error(), "env -u BASHY_FLEET_TOKEN") || !strings.Contains(err.Error(), "bashy login") {
		t.Fatalf("err = %v", err)
	}
}
