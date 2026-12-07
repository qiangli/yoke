package weave

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/contacts"
	"github.com/qiangli/yoke/pkg/contacts/book"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/social"
)

// TestChatReadLocalSeatShowsLocalMailThread proves chat read of a local seat
// presents the local board (mb) thread between the reader and that seat.
func TestChatReadLocalSeatShowsLocalMailThread(t *testing.T) {
	home := t.TempDir()
	t.Chdir(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_MB_DIR", filepath.Join(home, "mb"))
	t.Setenv("BASHY_MEET_DIR", filepath.Join(home, "meet"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	if err := os.MkdirAll(filepath.Join(home, "config", "outpost"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config", "outpost", "agent.json"), []byte(`{"cloudbox":{"host":"local-outpost"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	prevNames, prevResolve := bus.FleetNames, bus.FleetResolveName
	bus.FleetNames = func() []string { return []string{"alice", "claude", "bob"} }
	bus.FleetResolveName = func(s string) string { return s }
	t.Cleanup(func() { bus.FleetNames, bus.FleetResolveName = prevNames, prevResolve })
	prevStore := bus.InstanceStoreFn
	store := fleet.NewInstanceStore(filepath.Join(home, "instances"))
	bus.InstanceStoreFn = func() *fleet.InstanceStore { return store }
	t.Cleanup(func() { bus.InstanceStoreFn = prevStore })
	prevDetect := bus.DetectHarness
	bus.DetectHarness = nil
	t.Cleanup(func() { bus.DetectHarness = prevDetect })
	t.Setenv(bus.AdHocIdentityEnv, "off")
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/alice")
	t.Setenv("USER", "alice")

	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := NewOutpostChatCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	if out, err := run("send", "claude", "hello local seat"); err != nil {
		t.Fatalf("send to local seat: %v\n%s", err, out)
	}
	// An unrelated directed post must not leak into the alice/claude thread.
	if out, err := run("send", "bob", "unrelated bob message"); err != nil {
		t.Fatalf("send to bob: %v\n%s", err, out)
	}
	// Reply in the other direction, speaking as the local seat.
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/claude")
	t.Setenv("USER", "claude")
	if out, err := run("send", "alice", "reply from local seat"); err != nil {
		t.Fatalf("reply from local seat: %v\n%s", err, out)
	}
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/alice")
	t.Setenv("USER", "alice")

	out, err := run("read", "claude")
	if err != nil {
		t.Fatalf("read local seat: %v\n%s", err, out)
	}
	for _, body := range []string{"hello local seat", "reply from local seat"} {
		if strings.Count(out, body) != 1 {
			t.Fatalf("want exactly one copy of %q in read output %q", body, out)
		}
	}
	if strings.Contains(out, "unrelated bob message") {
		t.Fatalf("unrelated post leaked into local thread: %q", out)
	}
	// A qualified seat on this outpost names the same local thread.
	out2, err := run("read", "claude@local-outpost")
	if err != nil {
		t.Fatalf("read qualified local seat: %v\n%s", err, out2)
	}
	if strings.Count(out2, "hello local seat") != 1 || strings.Count(out2, "reply from local seat") != 1 {
		t.Fatalf("qualified local read = %q", out2)
	}
	// Read is read-only: repeating it shows the same thread once per message.
	out3, err := run("read", "claude")
	if err != nil {
		t.Fatalf("re-read local seat: %v\n%s", err, out3)
	}
	if strings.Count(out3, "hello local seat") != 1 {
		t.Fatalf("re-read duplicated a message: %q", out3)
	}
}

func TestChatSendAndListNamelessContact(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("BASHY_CLOUDBOX_URL", "https://contacts.example.invalid")
	t.Setenv("BASHY_FLEET_TOKEN", "fixture")
	cache, _, _, err := book.Connection("", "")
	if err != nil {
		t.Fatal(err)
	}
	const id = "00000000-0000-4000-8000-000000000001"
	_, err = cache.Update(func(b *book.Book) error {
		b.Cards[id] = social.View{ID: id, Card: social.Card{DisplayName: "  "}}
		b.Cards["named"] = social.View{ID: "named", Card: social.Card{DisplayName: "Contact"}}
		b.Members = map[string]string{id: "contact@example.invalid"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	list := contacts.NewContactsCmd()
	var out bytes.Buffer
	list.SetOut(&out)
	list.SetArgs([]string{"list"})
	if err := list.Execute(); err != nil {
		t.Fatal(err)
	}
	const diagnostic = "this contact's card has no name, so it cannot be addressed; the card's owner must run bashy profile card set --circle C name=NAME or bashy profile card set --public name=NAME"
	for _, line := range []string{id + "\t" + diagnostic + "\n", "named\tContact\n", "Nameless cards: 1\n"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("missing %q in %q", line, out.String())
		}
	}
	prev := bus.InstanceStoreFn
	bus.InstanceStoreFn = func() *fleet.InstanceStore { return fleet.NewInstanceStore(filepath.Join(home, "instances")) }
	t.Cleanup(func() { bus.InstanceStoreFn = prev })
	cmd := NewOutpostChatCmd()
	cmd.SetArgs([]string{"send", id, "hello"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), diagnostic) {
		t.Fatalf("chat send: %v", err)
	}
}
