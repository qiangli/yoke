package team

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// A helper started from a pool session stands under the member that holds
// the session. The session's own card carries no member name.
func TestTeamVisibleStarter(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	for _, nick := range []string{"moss", "lark", "reed", "fern", "sage"} {
		if err := fleet.New().SaveAgent(fleet.Agent{Name: "tm-" + nick, Nick: nick, Tool: "claude", Model: "m1"}); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := agentpool.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"sessions":[{"id":"pool-abc","agent":{"name":"tm-moss"},"lease":"x"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []room.Card{
		{ID: "pool-abc", Nick: "pool-abc", Mode: "interactive", Principal: "dhnt:agent/pool-abc"},
		{ID: "oneshot-1", Member: "lark", Mode: "oneshot", LaunchedBy: "pool-abc"},
		{ID: "oneshot-2", Member: "reed", Mode: "oneshot", Principal: "dhnt:agent/pool-abc"},
		{ID: "oneshot-3", Member: "fern", Mode: "oneshot", LaunchedBy: "oneshot-gone"},
		{ID: "oneshot-4", Member: "sage", Mode: "oneshot", LaunchedBy: "pool-abc", LaunchStart: "an earlier session"},
	} {
		c.PID, c.Joined = os.Getpid(), time.Now().UTC().Format(time.RFC3339)
		if err := room.Join(c); err != nil {
			t.Fatal(err)
		}
		defer room.Leave(c.ID)
	}
	rows, err := PeekMembers()
	if err != nil {
		t.Fatal(err)
	}
	starter := map[string]string{"tm-moss": "", "tm-lark": "tm-moss", "tm-reed": "tm-moss", "tm-fern": "", "tm-sage": ""}
	if len(rows) != len(starter) {
		t.Fatalf("%+v", rows)
	}
	for _, m := range rows {
		if m.Starter != starter[m.Name] {
			t.Errorf("%s: starter %q, want %q", m.Name, m.Starter, starter[m.Name])
		}
	}
	lines, err := Reporting()
	if err != nil {
		t.Fatal(err)
	}
	parent := map[string]string{"tm-moss": "owner", "tm-lark": "member:tm-moss", "tm-reed": "member:tm-moss", "tm-fern": "owner", "tm-sage": "owner"}
	for _, l := range lines {
		if want, ok := parent[l.Member]; ok && l.ReportsTo != want {
			t.Errorf("%s reports to %q, want %q", l.Member, l.ReportsTo, want)
		}
	}
}
