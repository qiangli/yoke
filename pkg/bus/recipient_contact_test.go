package bus

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/social"
)

func recipientBook(t *testing.T, change func(*book.Book) error) {
	t.Helper()
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_CLOUDBOX_URL", "https://contacts.example.invalid")
	t.Setenv("BASHY_FLEET_TOKEN", "fixture")
	cache, _, _, err := book.Connection("", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Update(change); err != nil {
		t.Fatal(err)
	}
}

func TestContactEmailIsResolvedBeforeRelay(t *testing.T) {
	isolate(t)
	instStore(t)
	const email = "recipient@example.invalid"
	recipientBook(t, func(b *book.Book) error {
		b.Cards["person"] = social.View{ID: "person", Card: social.Card{DisplayName: "Recipient"}}
		b.Members = map[string]string{"person": email}
		return nil
	})
	sent, resolves := wireRemote(t, nil)
	before := boardLen(t)
	_, err := Send(SendRequest{From: "tester", To: email, Body: "hello"})
	var refusal *RecipientError
	if !errors.As(err, &refusal) || refusal.Reason != ReasonContactRoute {
		t.Errorf("got %v, want a resolved contact with no board transport", err)
	}
	if *resolves != 0 || len(*sent) != 0 || boardLen(t) != before {
		t.Fatalf("contact email escaped to the board or relay: roster lookups=%d, relayed=%d, board grew=%t",
			*resolves, len(*sent), boardLen(t) != before)
	}
}

func TestResolveRecipientContactBook(t *testing.T) {
	isolate(t)
	instStore(t)
	oldFleet := FleetNames
	FleetNames = func() []string { return []string{"local-agent", "overlap"} }
	t.Cleanup(func() { FleetNames = oldFleet })
	const email = "recipient@example.invalid"
	const former = "former@example.invalid"
	const public = "public@example.invalid"
	recipientBook(t, func(b *book.Book) error {
		b.Cards = map[string]social.View{
			"contact": {ID: "contact", Card: social.Card{
				DisplayName: "Contact Name",
				Emails:      []string{"published@example.invalid"},
				Agents:      []social.AgentEntry{{Name: "@steward"}},
			}},
			"nameless":        {ID: "nameless", Card: social.Card{}},
			"overlap-profile": {ID: "overlap-profile", Card: social.Card{DisplayName: "overlap"}},
			"twin-first":      {ID: "twin-first", Card: social.Card{DisplayName: "Twin"}},
			"twin-second":     {ID: "twin-second", Card: social.Card{DisplayName: "Twin"}},
			"public":          {ID: "public", Card: social.Card{DisplayName: "Public Card", Emails: []string{public}}},
		}
		b.Members = map[string]string{
			"nameless":        "nameless@example.invalid",
			"contact":         email,
			"overlap-profile": "overlap@example.invalid",
			"twin-first":      "first@example.invalid",
			"twin-second":     "second@example.invalid",
		}
		b.FormerMembers = map[string]book.FormerMember{"former": {Email: former, Name: "Former Member"}}
		return nil
	})
	sent, resolves := wireRemote(t, nil)
	for _, tc := range []struct {
		name, typed, kind, addr, seat, reason, next string
	}{
		{name: "local fleet agent", typed: "@local-agent", kind: TargetAgent, addr: "local-agent"},
		{name: "contact by display name", typed: "@Contact Name", kind: TargetContact, addr: "contact", seat: "steward"},
		{name: "nameless contact by email", typed: "nameless@example.invalid", reason: ReasonNamelessContact},
		{name: "contact by profile id", typed: "contact", kind: TargetContact, addr: "contact", seat: "steward"},
		{name: "contact by account email", typed: strings.ToUpper(email), kind: TargetContact, addr: "contact", seat: "steward"},
		{name: "contact by card email", typed: "published@example.invalid", kind: TargetContact, addr: "contact", seat: "steward"},
		{name: "local agent wins collision", typed: "overlap", kind: TargetAgent, addr: "overlap"},
		{name: "profile ID disambiguates collision", typed: "overlap-profile", kind: TargetContact, addr: "overlap-profile", seat: "owner"},
		{name: "unrecognized name", typed: "missing-contact", reason: ReasonUnresolved, next: "bashy contacts add -- missing-contact"},
		{name: "unrecognized email", typed: "missing@example.invalid", reason: ReasonUnresolved, next: "bashy member invite -- missing@example.invalid"},
		{name: "ambiguous display name", typed: "Twin", reason: ReasonAmbiguous, next: "bashy contacts list"},
		{name: "contact outside circle", typed: "Public Card", reason: ReasonNotInCircle, next: "bashy member invite -- " + public},
		{name: "membership ended by name", typed: "Former Member", reason: ReasonMembershipEnded, next: "bashy member invite -- " + former},
		{name: "membership ended by email", typed: former, reason: ReasonMembershipEnded, next: "bashy member invite -- " + former},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, err := ResolveRecipient(tc.typed)
			if tc.reason == "" {
				if err != nil || rec.Kind != tc.kind || rec.Addr != tc.addr {
					t.Fatalf("ResolveRecipient(%q) = %+v, %v", tc.typed, rec, err)
				}
				if tc.seat != "" && (rec.Contact == nil || rec.Contact.Seat != tc.seat) {
					t.Fatalf("contact = %+v, want seat %q", rec.Contact, tc.seat)
				}
				return
			}
			check := func(err error) {
				t.Helper()
				var refusal *RecipientError
				if !errors.As(err, &refusal) || refusal.Reason != tc.reason || refusal.Next != tc.next ||
					!strings.Contains(err.Error(), "["+tc.reason+"]") || !strings.Contains(err.Error(), tc.next) {
					t.Fatalf("got %v, want reason %q and action %q", err, tc.reason, tc.next)
				}
			}
			check(err)
			before, lookups := boardLen(t), *resolves
			cmd := NewMessageBoardCmd()
			cmd.SetArgs([]string{"send", "--", tc.typed, "delivery must be refused"})
			check(cmd.Execute())
			if boardLen(t) != before || len(*sent) != 0 {
				t.Fatal("invalid recipient was sent to the board or relay")
			}
			if tc.reason != ReasonUnresolved && *resolves != lookups {
				t.Fatal("definitive refusal fell through to the relay")
			}
		})
	}
}

func TestContactEmailOnThisOutpostDomain(t *testing.T) {
	isolate(t)
	instStore(t)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "outpost")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"host":"paired.example.invalid"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const email = "alice@paired.example.invalid"
	recipientBook(t, func(b *book.Book) error {
		b.Cards["p-alice"] = social.View{ID: "p-alice", Card: social.Card{DisplayName: "Alice"}}
		b.Members = map[string]string{"p-alice": email}
		return nil
	})
	rec, err := ResolveRecipient(email, func(name string) (string, bool) { return name, name == "alice" })
	if err != nil || rec.Kind != TargetContact || rec.Addr != "p-alice" {
		t.Fatalf("contact whose email looks like a local seat = %+v, %v", rec, err)
	}
}
