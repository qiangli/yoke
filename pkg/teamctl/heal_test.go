//go:build !windows

package teamctl

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestTeamHealSwitchAndStatusJSON(t *testing.T) {
	namedFixture(t)
	home := os.Getenv("BASHY_HOME")
	settingsFile := filepath.Join(home, "team", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settingsFile), 0o700); err != nil {
		t.Fatal(err)
	}
	// Preserve existing order_approval setting across heal toggles.
	if err := os.WriteFile(settingsFile, []byte(`{"order_approval":false}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := runTeam(t, "heal", "off"); err != nil {
		t.Fatal(err)
	}
	if on, err := teamrun.HealEnabled(); err != nil || on {
		t.Fatalf("expected heal off, got on=%v err=%v", on, err)
	}
	if ask, err := approvalNeeded(); err != nil || ask {
		t.Fatalf("order_approval was clobbered: ask=%v err=%v", ask, err)
	}

	if _, err := runTeam(t, "heal", "on"); err != nil {
		t.Fatal(err)
	}
	if _, err := runTeam(t, "heal", "off", "--session", "alpha"); err != nil {
		t.Fatal(err)
	}
	if on, explicit, err := teamrun.HealSessionEnabled("alpha", "alpha", true); err != nil || !explicit || on {
		t.Fatalf("expected alpha off explicitly, got on=%v explicit=%v err=%v", on, explicit, err)
	}
	if on, explicit, err := teamrun.HealSessionEnabled("beta", "beta", true); err != nil || explicit || !on {
		t.Fatalf("expected beta default on, got on=%v explicit=%v err=%v", on, explicit, err)
	}

	// Record a heal step and verify both `team status --json` and `team status alpha --json` report it.
	at := time.Date(2027, 1, 1, 15, 0, 0, 0, time.UTC)
	step := teamrun.HealStep{
		At:      at,
		Session: "alpha-win",
		Member:  "alpha",
		Action:  "free",
		Reason:  "free since 2027-01-01T14:35:00Z (25m0s after last turn)",
	}
	if err := teamrun.UpdateHealSessions(func(m map[string]teamrun.HealSessionState) ([]teamrun.HealStep, error) {
		cp := step
		m[teamrun.HealSessionKey("alpha-win", os.Getpid(), "s1")] = teamrun.HealSessionState{
			Session:     "alpha-win",
			Member:      "alpha",
			PID:         os.Getpid(),
			HolderStart: "s1",
			FreeSince:   at.Add(-25 * time.Minute),
			LastStep:    &cp,
		}
		return []teamrun.HealStep{step}, nil
	}); err != nil {
		t.Fatal(err)
	}

	rawAll, err := runTeam(t, "status", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var st teamrun.State
	if err := json.Unmarshal([]byte(rawAll), &st); err != nil {
		t.Fatalf("unmarshal team status --json: %v\n%s", err, rawAll)
	}
	if st.LastHeal == nil || st.LastHeal.Action != "free" || st.LastHeal.Session != "alpha-win" || !st.LastHeal.At.Equal(at) {
		t.Fatalf("last_heal in team status --json = %+v", st.LastHeal)
	}

	join(t, room.Card{ID: "alpha-win", Mode: "session", Member: "alpha"})
	inspectNamed = func() (inventory, error) {
		return inventory{
			live:    []teamrun.Agent{{Name: "alpha", ID: "alpha-win", Kind: "session"}},
			members: []team.Member{{Name: "alpha", Session: "alpha-win", Activity: "free"}},
		}, nil
	}
	rawNamed, err := runTeam(t, "status", "alpha", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var named Result
	if err := json.Unmarshal([]byte(rawNamed), &named); err != nil {
		t.Fatalf("unmarshal team status alpha --json: %v\n%s", err, rawNamed)
	}
	if named.LastHeal == nil || named.LastHeal.Action != "free" || len(named.Windows) != 1 || named.Windows[0].Activity != "free" {
		t.Fatalf("named status = %+v", named)
	}
}
