package contacts_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/social"
	"github.com/spf13/cobra"
)

func run(base, token string, cmd *cobra.Command, args ...string) (string, error) {
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{"--master", base, "--token", token}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func TestContactBook(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	f := cloudboxfake.New(t)
	address := func(name string) string { return name + "@" + "example.invalid" }
	alice := f.AddOwner(address("alice"))
	bob := f.AddOwner(address("bob"))
	pat := f.AddOwner(address("pat"))
	f.AddOwner(address("pending"))
	member := func(token string, args ...string) string {
		t.Helper()
		out, err := run(f.URL(), token, fleet.NewMemberCmd(), args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	cardRequests := make(chan string, 4)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cardRequests <- r.URL.RequestURI()
		fmt.Fprint(w, `{"name":"Steward"}`)
	}))
	t.Cleanup(server.Close)
	oldResolver := agentcard.DefaultResolver
	agentcard.DefaultResolver = agentcard.NewResolver(server.Client())
	t.Cleanup(func() { agentcard.DefaultResolver = oldResolver })
	cardURL := server.URL + "/roles/steward?view=contact"

	f.SeedProfile(address("alice"), social.Profile{ID: "p-alice", Visibility: "public", Cards: map[string]social.Card{
		"public": {DisplayName: "Alice Public", Emails: []string{address("public")}},
		"team":   {DisplayName: "Alice Team", Agents: []social.AgentEntry{{Name: "@steward", A2ACardURL: cardURL}}},
		"family": {DisplayName: "Alice Family", Phones: []string{"555-0100"}},
	}})
	f.SeedProfile(address("pending"), social.Profile{ID: "p-pending", Visibility: "public", Cards: map[string]social.Card{
		"public": {DisplayName: "Pending"},
	}})
	f.SeedProfile(address("pat"), social.Profile{ID: "p-pat", Visibility: "public", Cards: map[string]social.Card{
		"public": {DisplayName: "Pat"},
	}})
	var invite struct {
		Invitation struct{ ID string }
	}
	if err := json.Unmarshal([]byte(member(alice, "invite", address("bob"), "--circle", "team", "--json")), &invite); err != nil {
		t.Fatal(err)
	}
	member(bob, "accept", invite.Invitation.ID)
	member(bob, "add", address("pending"))

	read := func(token string, args ...string) string {
		t.Helper()
		got, err := run(f.URL(), token, contacts.NewContactsCmd(), args...)
		if err != nil {
			t.Fatalf("contacts %v: %v", args, err)
		}
		return got
	}
	assertContains := func(out, want string) {
		t.Helper()
		if !strings.Contains(out, want) {
			t.Fatalf("expected %q in %q", want, out)
		}
	}
	assertAbsent := func(out, unwanted string) {
		t.Helper()
		if strings.Contains(out, unwanted) {
			t.Fatalf("unexpected %q in %q", unwanted, out)
		}
	}

	// Explicit follows fetch the public audience even for a current member.
	assertContains(read(bob, "add", server.URL+"/p-alice"), "Alice Public")
	assertContains(read(bob, "add", "p-pat"), "Pat")
	got := read(bob, "sync", "--json")
	assertContains(got, "Alice Team")
	assertAbsent(got, "Alice Public")
	assertAbsent(got, "Alice Family")
	assertAbsent(got, "Pending")
	assertContains(got, "Pat")
	assertContains(read(bob, "show", "alice team"), cardURL)
	assertContains(read(bob, "list"), "p-alice")
	assertAbsent(read(pat, "list"), "Alice")
	assertContains(read(bob, "reach", "p-alice"), "@steward")

	t.Setenv("BASHY_CLOUDBOX_URL", f.URL())
	t.Setenv("BASHY_FLEET_TOKEN", bob)
	for _, name := range []string{"Alice Team", "p-alice", "ALICE@EXAMPLE.INVALID"} {
		if email, err := contacts.ChatAddress(name); err != nil || email != address("alice") {
			t.Fatalf("sphere address for %q = %q, %v", name, email, err)
		}
	}
	if email, err := contacts.ChatAddress("Pat"); err == nil {
		t.Fatalf("public follow unexpectedly resolved to a routing email: %q", email)
	}

	var route struct{ Herald string }
	if err := json.Unmarshal([]byte(read(bob, "reach", "p-alice", "--herald", "--json")), &route); err != nil {
		t.Fatal(err)
	}
	peer, err := herald.NewBook("").Get(strings.TrimPrefix(route.Herald, "herald:"))
	if err != nil || peer.AgentCardURL != cardURL {
		t.Fatalf("registered peer = %+v, %v", peer, err)
	}
	select {
	case got := <-cardRequests:
		if got != "/roles/steward?view=contact" {
			t.Fatalf("card request = %q", got)
		}
	default:
		t.Fatal("herald did not fetch the published card")
	}
	assertContains(read(bob, "reach", "p-alice", "--herald"), route.Herald)

	vcard := read(bob, "export", "--format", "vcard")
	if strings.Count(vcard, "BEGIN:VCARD") != 2 {
		t.Fatalf("unexpected export %q", vcard)
	}
	assertAbsent(vcard, address("alice"))
	assertContains(read(bob, "export", "--format", "json"), "Alice Team")
	info, err := os.Stat(filepath.Join(home, "contacts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("cache permissions = %v", info.Mode().Perm())
	}

	f.SeedProfile(address("pat"), social.Profile{ID: "p-pat", Visibility: "private"})
	member(alice, "rm", address("bob"))
	got = read(bob, "sync")
	assertAbsent(got, "Pat")
	assertAbsent(got, "Alice Team")
	assertContains(got, "Alice Public")
	assertContains(read(bob, "reach", "p-alice"), address("public"))

	for _, id := range []string{"p-missing", "p-pat"} {
		_, err := run(f.URL(), bob, contacts.NewContactsCmd(), "add", id)
		if err == nil || err.Error() != "contacts: profile not visible" {
			t.Fatalf("add %s: %v", id, err)
		}
	}
}
