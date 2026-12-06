package weave

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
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
