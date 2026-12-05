package bus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQualifiedThisOutpostIsLocal(t *testing.T) {
	isolate(t)
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	dir := filepath.Join(config, "outpost")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent.json"), []byte(`{"cloudbox":{"host":"outpost-local"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if IsRemoteAddress("reader@OUTPOST-LOCAL") || !IsRemoteAddress("reader@outpost-other") {
		t.Fatal("the qualified local address was not distinguished from a remote address")
	}
	if _, err := ResolveRecipient("reader@OUTPOST-LOCAL", func(name string) (string, bool) {
		return name, name == "reader"
	}); err != nil {
		t.Fatalf("local roster lookup: %v", err)
	}
	_, resolutions := wireRemote(t, nil)
	if _, err := Send(SendRequest{From: "tester", To: "absent@outpost-local", Body: "fixture"}); err == nil || *resolutions != 0 {
		t.Fatalf("unknown local seat tried %d remote lookups: %v", *resolutions, err)
	}
	if _, _, err := notifyMailbox("tester", "mb:reader@outpost-local", "fixture"); err == nil ||
		!strings.Contains(err.Error(), "bashy notify") || *resolutions != 0 {
		t.Fatalf("local mailbox sink tried %d remote lookups: %v", *resolutions, err)
	}
}
