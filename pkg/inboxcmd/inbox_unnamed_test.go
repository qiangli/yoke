package inboxcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// Every session started without a name carries one name, so that name owns no
// mailbox: the refusal says how to start a session with a name of its own.
// The name is registered as an agent here, so only that refusal stands in the
// way.
func TestInboxIsNotReadUnderTheNameOfASessionStartedWithoutOne(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_ROOT", t.TempDir())
	t.Setenv("BASHY_MB_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	t.Setenv("BASHY_INSTANCE", "")
	t.Setenv("BASHY_INSTANCE_UUID", "")
	agents := filepath.Join(home, ".config", "bashy", "agents")
	if err := os.MkdirAll(agents, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "name: " + fleet.UnnamedAgent + "\nkind: agent\ntool: claude\nmodel: opus5\n"
	if err := os.WriteFile(filepath.Join(agents, fleet.UnnamedAgent+".yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	refused := func(t *testing.T, as string) {
		t.Helper()
		reader, err := resolveInboxReader(as)
		if err == nil {
			t.Fatalf("--as %q reads as %q", as, reader)
		}
		for _, want := range []string{"started without a name", "bashy chat --agent NAME"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("--as %q: refusal lacks %q: %v", as, want, err)
			}
		}
	}
	t.Run("the session itself", func(t *testing.T) {
		t.Setenv("BASHY_AGENT", fleet.UnnamedAgent)
		t.Setenv("BASHY_AGENT_ID", fleet.UnnamedAgent)
		t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+fleet.UnnamedAgent)
		refused(t, "")
		refused(t, fleet.UnnamedAgent)
		refused(t, "dhnt:agent/"+fleet.UnnamedAgent)
	})
	t.Run("a session with no name that gives the name by hand", func(t *testing.T) {
		t.Setenv("BASHY_AGENT", "")
		t.Setenv("BASHY_AGENT_ID", "")
		t.Setenv("BASHY_PRINCIPAL", "")
		refused(t, fleet.UnnamedAgent)
	})
}
