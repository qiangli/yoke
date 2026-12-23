package offer

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/toolcmd"
	"github.com/spf13/cobra"
)

func offerFixture(t *testing.T) *[]string {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	schema := &fleet.CommandSchema{Flags: []fleet.CommandFlag{{Name: "count", Type: "int"}}}
	if err := fleet.New().SaveCommand(fleet.Command{Name: "fixture-counter", Synopsis: "Count", Exec: []string{"fixture-counter"}, Args: schema, Effects: []string{"read"}}); err != nil {
		t.Fatal(err)
	}
	old := outpostRun
	t.Cleanup(func() { outpostRun = old })
	var calls []string
	outpostRun = func(ctx context.Context, args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		if args[1] == "secret" {
			return []byte("fixture"), nil
		}
		return []byte(`{"apps":[]}`), nil
	}
	return &calls
}
func TestRemoteOwnerAudience(t *testing.T) {
	calls := offerFixture(t)
	for _, flag := range []string{"--circle", "--group", "--email"} {
		if _, err := runMount(t, NewOfferCmd(), "fixture-counter", "--owner", flag, "team"); err == nil || len(*calls) > 0 {
			t.Fatal(flag)
		}
	}
	out, err := runMount(t, NewOfferCmd(), "fixture-counter", "--owner", "--json")
	if err != nil || !strings.Contains(out, `"owner":true`) || strings.Contains(strings.Join(*calls, " "), "apps share") {
		t.Fatalf("%v %s", err, out)
	}
}
func TestRemoteSharedAudiences(t *testing.T) {
	calls := offerFixture(t)
	_, err := runMount(t, NewOfferCmd(), "fixture-counter", "--circle", "team", "--group", "crew", "--email", "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--circle team", "--group crew", "--email member@example.test"} {
		if !strings.Contains(strings.Join(*calls, " "), "apps share offer-fixture-counter "+want) {
			t.Fatal(want)
		}
	}
}
func TestRemoteInternalNames(t *testing.T) {
	c := fleet.New(fleet.WithRoot(t.TempDir()))
	for _, name := range []string{"bash", "bashy", "sprint", "weave", "chat"} {
		if c.InternalOfferName(name) == nil {
			t.Error(name)
		}
	}
}

func pairedOffer(t *testing.T, account string, redirect string) string {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{"HOME", "BASHY_HOME", "USERPROFILE", "XDG_CONFIG_HOME", "BASHY_FLEET_DIR", "PATH"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"BASHY_FLEET_TOKEN", "BASHY_API_KEY", "BASHY_CLOUDBOX_URL", "BASHY_SATELLITE_URL"} {
		t.Setenv(name, "")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/tokens/exchange" {
			if r.Header.Get("Authorization") != "Bearer "+account {
				t.Error("wrong account")
			}
			if redirect != "" {
				http.Redirect(w, r, redirect, 307)
				return
			}
			_ = json.NewEncoder(w).Encode(fleet.TokenExchangeResponse{Token: "short-lived", ExpiresAt: time.Now().Add(time.Minute)})
			return
		}
		if r.Header.Get("Authorization") != "Bearer short-lived" {
			t.Error("wrong app credential")
		}
		if r.Method == "GET" {
			_, _ = w.Write([]byte(`{"definition":{"name":"sample","class":"tool","description":"Count","effects":["read"],"unit":"call","input":{"type":"object","properties":{"count":{"type":"integer"}}}},"digest":"fixture"}`))
			return
		}
		var body struct {
			ID string `json:"request_id"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || body.ID != "job-1" {
			t.Error("missing request ID")
		}
		_, _ = w.Write([]byte(`{"result":{"ok":true}}`))
	}))
	t.Cleanup(srv.Close)
	dir := filepath.Join(home, "outpost")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"attachments":[{"endpoint":"`+srv.URL+`","token":"paired-fixture"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	return srv.URL
}
func TestRemotePairedCall(t *testing.T) {
	pairedOffer(t, "paired-fixture", "")
	out, err := runMount(t, newRemoteCallCmd(), "host", "sample", "--request-id", "job-1", "--count", "2")
	if err != nil || !strings.Contains(out, `"ok":true`) || strings.Contains(out, "paired-fixture") {
		t.Fatalf("paired call: %v", err)
	}
}
func TestRemotePairedAdd(t *testing.T) {
	pairedOffer(t, "paired-fixture", "")
	opts := []fleet.Option{fleet.WithRoot(t.TempDir())}
	out, err := runMount(t, newRemoteAddCmd(opts), "host", "sample", "--json")
	if err != nil {
		t.Fatal(err)
	}
	rec, ok := fleet.New(opts...).Command("sample")
	raw, _ := json.Marshal(rec)
	if !ok || strings.Contains(out+string(raw), "paired-fixture") || strings.Contains(out+string(raw), "short-lived") {
		t.Fatal("invalid mount")
	}
}
func TestRemoteExplicitToken(t *testing.T) {
	pairedOffer(t, "explicit", "")
	t.Setenv("BASHY_FLEET_TOKEN", "explicit")
	if _, _, err := remoteEndpoint(t.Context(), "host", "sample"); err != nil {
		t.Fatal(err)
	}
}
func TestRemoteTokenBoundary(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached unrelated origin") }))
	defer other.Close()
	pairedOffer(t, "paired-fixture", other.URL)
	if _, _, err := remoteEndpoint(t.Context(), "host", "sample"); err == nil {
		t.Fatal("redirect accepted")
	}
	t.Setenv("BASHY_SATELLITE_URL", other.URL)
	if _, _, err := remoteEndpoint(t.Context(), "host", "sample"); err == nil {
		t.Fatal("wrong origin")
	}
}

func TestRemoteSignInFix(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"HOME", "BASHY_HOME", "USERPROFILE", "XDG_CONFIG_HOME", "PATH"} {
		t.Setenv(name, home)
	}
	for _, name := range []string{"BASHY_SATELLITE_URL", "BASHY_FLEET_TOKEN", "BASHY_API_KEY", "BASHY_CLOUDBOX_URL"} {
		t.Setenv(name, "")
	}
	for _, cmd := range []*cobra.Command{newRemoteCallCmd(), newRemoteAddCmd(nil)} {
		_, err := runMount(t, cmd, "host", "sample")
		if err == nil || !strings.Contains(err.Error(), "not signed in") || !strings.Contains(err.Error(), "bashy login") || strings.Contains(err.Error(), "TOKEN") {
			t.Errorf("sign-in diagnostic: %v", err)
		}
	}
}
func TestRemoteMissingFix(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if err := toolcmd.SavePeer("host", toolcmd.PeerDoor{URL: srv.URL, Credential: "bpeer_fixture"}); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []*cobra.Command{newRemoteCallCmd(), newRemoteAddCmd(nil)} {
		_, err := runMount(t, cmd, "host", "sample")
		if err == nil || !strings.Contains(err.Error(), "host has no offer named sample") || !strings.Contains(err.Error(), "bashy offer list --json") {
			t.Errorf("missing offer diagnostic: %v", err)
		}
	}
}
