// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package meet

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// The chat takes the roles from the seats it shows. A second window of a member
// has no share in the role its other session holds.
func TestTodaySeatRoles(t *testing.T) {
	old, oldHost := todaySteward, todayHostRoles
	t.Cleanup(func() { todaySteward, todayHostRoles = old, oldHost })
	todayHostRoles = func(time.Time) func(...string) []string {
		return func(ids ...string) []string {
			if slices.Contains(ids, "deputy-instance") {
				return []string{"deputy"}
			}
			return nil
		}
	}
	steward := room.Card{ID: "reed-window", Member: "reed"}
	todaySteward = func([]room.Card) (room.Card, bool) { return steward, true }
	seats := []TodaySeat{
		{ID: "assistant", Name: "Moss"},
		{ID: "manager:7", Name: "moss"},
		{ID: "manager:8", Name: "lark"},
		{ID: "supervisor:8", Name: "wren"},
		{ID: "member:fern", Name: "fern"},
		{ID: "session:reed-window", Name: "reed", card: steward},
		{ID: "session:kite-window", Name: "kite", card: room.Card{ID: "kite-window", Member: "kite", Instance: "deputy-instance"}},
		{ID: "session:moss-window", Name: "moss", card: room.Card{ID: "moss-window", Member: "moss"}},
	}
	read := func() string {
		kinds := todaySeatRoles(seats, "moss")
		var out []string
		for _, s := range seats {
			out = append(out, s.ID+"="+strings.Join(kinds(s), "+"))
		}
		return strings.Join(out, " ")
	}
	const want = "assistant=assistant+manager manager:7=assistant+manager manager:8=manager supervisor:8= member:fern=worker session:reed-window=steward session:kite-window=deputy session:moss-window=worker"
	if got := read(); got != want {
		t.Errorf("roles\n%s, want\n%s", got, want)
	}
	// Without a steward nobody has the role, also not a seat without a session.
	steward = room.Card{}
	if got := read(); strings.Contains(got, "steward") {
		t.Errorf("no steward runs: %s", got)
	}
}

// A window's level is the member's only while it runs the member's own model.
func TestWindowLevelSource(t *testing.T) {
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	cat := fleet.New()
	for _, m := range []fleet.Model{{Name: "own-model", Display: "Own", Band: 4, BandSource: fleet.BandMeasured}, {Name: "other-model", Display: "Other", Band: 4}} {
		if err := cat.SaveModel(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "reed", Nick: "Reed", Tool: "codex", Model: "own-model"}); err != nil {
		t.Fatal(err)
	}
	labels := func(string) fleet.AgentLabel {
		return fleet.AgentLabel{Nick: "Reed", Level: 4, Source: fleet.BandMeasured}
	}
	for model, measured := range map[string]bool{"": true, "own-model": true, "other-model": false, "/private/path": false} {
		l := windowLabel(cat, labels, TodaySeat{ID: "session:x", card: room.Card{ID: "x", Member: "reed", Tool: "codex", Model: model, Band: 4}})
		if l.Measured() != measured || l.Level != 4 || strings.Contains(l.Text(), "private") {
			t.Errorf("model %q: %+v", model, l)
		}
	}
}
