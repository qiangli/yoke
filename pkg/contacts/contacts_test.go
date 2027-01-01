package contacts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/herald"
	"github.com/qiangli/yoke/pkg/room"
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
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_HOME", home)
	// The owner steps of this test run with no agent signal at all, also when
	// the test itself is started from inside an agent session.
	for _, key := range append(fleet.MarkerEnvs(),
		"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID") {
		t.Setenv(key, "")
	}
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	t.Setenv("BASHY_FLEET_TOKEN", "")
	t.Setenv("BASHY_API_KEY", "")
	f := cloudboxfake.New(t)
	address := func(name string) string { return name + "@" + "example.invalid" }
	alice := f.AddOwner(address("alice"))
	bob := f.AddOwner(address("bob"))
	f.SeedProfile(address("bob"), social.Profile{ID: "p-bob", Visibility: social.VisibilityMembers})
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
		"team":   {DisplayName: "Alice Team", Agents: []social.AgentEntry{{Name: "@steward", A2ACardURL: cardURL, SphereChat: true}}},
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
	member(bob, "accept", invite.Invitation.ID, "--circle", "work")
	member(bob, "add", address("pending"))

	const circleAddress = "https://git.example.invalid/team/Message%73.git"
	const circleLink = circleAddress + "#bashy-circle-storage=team"
	if _, err := run(f.URL(), alice, social.NewProfileCmd(), "card", "set", "--circle", "team", "links="+circleLink); err != nil {
		t.Fatal(err)
	}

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
	var selected social.View
	if err := json.Unmarshal([]byte(read(bob, "show", "p-alice", "--json")), &selected); err != nil {
		t.Fatal(err)
	}
	if len(selected.Card.Links) != 1 || selected.Card.Links[0] != circleLink {
		t.Fatalf("circle member cached links = %q, want %q", selected.Card.Links, circleLink)
	}
	assertContains(got, "Alice Team")
	assertAbsent(got, "Alice Public")
	assertAbsent(got, "Alice Family")
	assertAbsent(got, "Pending")
	assertContains(got, "Pat")
	assertContains(read(bob, "show", "alice team"), cardURL)
	assertContains(read(bob, "list"), "p-alice")
	assertAbsent(read(pat, "list"), "Alice")
	routeText := read(bob, "reach", "p-alice")
	assertContains(routeText, "@steward")
	assertContains(routeText, "bashy sphere chat send --to steward -- p-alice TEXT")

	t.Setenv("BASHY_CLOUDBOX_URL", f.URL())
	t.Setenv("BASHY_FLEET_TOKEN", bob)
	if address, err := contacts.CircleStorage(t.Context(), "p-alice/team"); err != nil || address != circleAddress {
		t.Fatalf("member circle storage = %q, %v", address, err)
	}
	if _, err := contacts.CircleStorage(t.Context(), "p-alice/family"); err == nil || !strings.Contains(err.Error(), social.StorageMissing) {
		t.Fatalf("other circle storage = %v", err)
	}
	if got := contacts.CircleStorageAddresses(); len(got) != 1 || got[0] != circleAddress {
		t.Fatalf("inbox addresses before a mirror exists = %q", got)
	}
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

	// The owner's local circle is work, independent of Alice's team card.
	ctx := context.Background()
	read(bob, "scope", "allow", "reviewer", "chat", "circle:team")
	read(bob, "scope", "allow", "*", "chat", "circle:work")
	t.Setenv("BASHY_AGENT", "reviewer")
	if err := contacts.AuthorizeChat(ctx, address("alice"), "steward"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(f.URL(), bob, contacts.NewContactsCmd(), "reach", "p-alice", "--herald"); err == nil ||
		!strings.Contains(err.Error(), "contacts scope allow") {
		t.Fatalf("unscoped reach = %v", err)
	}
	if _, err := run(f.URL(), bob, contacts.NewContactsCmd(), "scope", "allow", "reviewer", "reach", "p-alice"); err == nil {
		t.Fatal("agent granted its own scope")
	}
	if _, err := run(f.URL(), bob, contacts.NewContactsCmd(), "log", "--json"); err == nil {
		t.Fatal("agent accessed the owner audit log")
	}
	t.Setenv("BASHY_AGENT", "")
	read(bob, "scope", "allow", "reviewer", "reach", "p-alice")
	read(bob, "scope", "deny", "reviewer", "chat", address("alice"))
	t.Setenv("BASHY_AGENT", "reviewer")
	assertContains(read(bob, "reach", "p-alice", "--herald"), route.Herald)
	if err := contacts.AuthorizeChat(ctx, address("alice"), "steward"); err == nil {
		t.Fatal("agent-specific denial did not take precedence over default")
	}
	t.Setenv("BASHY_AGENT", "")
	if err := contacts.AuthorizeChat(ctx, address("alice"), "steward"); err != nil {
		t.Fatalf("owner denied: %v", err)
	}
	var entries []book.Decision
	if err := json.Unmarshal([]byte(read(bob, "log", "--since", "1h", "--json")), &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 || entries[0].Decision != "allowed" || entries[1].Decision != "refused" ||
		entries[2].Decision != "allowed" || entries[3].Decision != "refused" {
		t.Fatalf("audit decisions = %+v", entries)
	}
	for _, entry := range entries {
		if entry.Agent != "reviewer" || entry.Contact != "p-alice" || entry.Route == "" || entry.Time.IsZero() {
			t.Fatalf("unattributed decision: %+v", entry)
		}
	}
	owner, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	events, _, err := room.ReadDelta(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	bells := 0
	for _, event := range events {
		if event.Type == "notify" && event.Topic == "contacts.scope" && event.To == owner.Username {
			bells++
		}
	}
	if bells != 2 {
		t.Fatalf("owner bells = %d, want 2", bells)
	}
	assertContains(read(bob, "scope", "list", "--json"), "circle:work")
	if out := read(bob, "log", "--since", time.Now().Add(time.Hour).Format(time.RFC3339), "--json"); strings.TrimSpace(out) != "[]" {
		t.Fatalf("future audit entries: %s", out)
	}
	for _, file := range []string{"contact-scopes.json", "contact-actions.jsonl"} {
		info, err := os.Stat(filepath.Join(home, file))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
			t.Fatalf("%s permissions = %v", file, info.Mode().Perm())
		}
	}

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
	member(bob, "rm", address("alice"))
	read(bob, "sync")
	for _, name := range []string{"p-alice", "Alice Public", address("alice")} {
		if _, err := bus.ResolveRecipient(name); err == nil || !strings.Contains(err.Error(), "[recipient-membership-ended]") {
			t.Fatalf("ended membership for %q: %v", name, err)
		}
	}

	for _, id := range []string{"p-missing", "p-pat"} {
		_, err := run(f.URL(), bob, contacts.NewContactsCmd(), "add", id)
		if err == nil || err.Error() != "contacts: profile not visible" {
			t.Fatalf("add %s: %v", id, err)
		}
	}
}
