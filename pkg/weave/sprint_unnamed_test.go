package weave

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// The verbs that take something under a name alone refuse the one name of
// every session started without a name, and say how to start a named session.
// The name is registered as an agent here, so only that refusal stands in the
// way.
func TestNothingIsTakenUnderTheNameOfASessionStartedWithoutOne(t *testing.T) {
	const manager = "agent-a"
	takeFixture(t, manager)
	seedAgent(t, fleet.UnnamedAgent)
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID"} {
		t.Setenv(key, fleet.UnnamedAgent)
	}
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+fleet.UnnamedAgent)
	t.Setenv("WEAVE_AGENT", "")
	t.Setenv("WEAVE_CONDUCTOR", "")

	refused := func(t *testing.T, args ...string) {
		t.Helper()
		out, code := runSprint(t, args...)
		if code == 0 {
			t.Fatalf("sprint %s succeeded under the name: %s", strings.Join(args, " "), out)
		}
		for _, want := range []string{"started without a name", "bashy chat --agent NAME"} {
			if !strings.Contains(out, want) {
				t.Fatalf("sprint %s: refusal lacks %q: %s", strings.Join(args, " "), want, out)
			}
		}
	}
	t.Run("sprint take", func(t *testing.T) {
		refused(t, "take", "1", "--owner", fleet.UnnamedAgent)
		refused(t, "take", "1", "--owner", "dhnt:agent/"+fleet.UnnamedAgent)
		if s, err := sprintOwnerSnapshot(1); err != nil || s.Lease != nil {
			t.Fatalf("a refused take left a lease: %+v %v", s.Lease, err)
		}
	})
	t.Run("story claim by the session's own name", func(t *testing.T) {
		refused(t, "claim", "1", "any-story")
	})
	t.Run("story claim by a name given by hand", func(t *testing.T) {
		refused(t, "claim", "1", "any-story", "--as", fleet.UnnamedAgent)
	})
	t.Run("saved lease token", func(t *testing.T) {
		if err := saveSprintLeaseToken(1, fleet.UnnamedAgent, "raw-token"); err != nil {
			t.Fatal(err)
		}
		if got := readSprintLeaseToken(1, fleet.UnnamedAgent); got != "" {
			t.Fatal("the token saved under the name is read by the name match")
		}
		if err := saveSprintLeaseToken(1, manager, "raw-token"); err != nil {
			t.Fatal(err)
		}
		if got := readSprintLeaseToken(1, manager); got != "raw-token" {
			t.Fatalf("a named holder's token = %q", got)
		}
	})
}
