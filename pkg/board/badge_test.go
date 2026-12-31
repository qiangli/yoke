// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package board

import (
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// A session of no registered agent shows display names only: a binding can hold
// a path or a credential.
func TestStrangerLabel(t *testing.T) {
	t.Setenv("BASHY_FLEET_DIR", t.TempDir())
	cat := fleet.New()
	if err := cat.SaveModel(fleet.Model{Name: "demo-model", Display: "Demo", Band: 3}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool, model string
		want        fleet.AgentLabel
	}{
		{"no-such-tool", "/private/key=secret", fleet.AgentLabel{Nick: "Agent", Level: 4}},
		{"no-such-tool", "demo-model", fleet.AgentLabel{Nick: "Agent", Model: "Demo", Level: 4}},
	} {
		if got := strangerLabel(cat, c.tool, c.model, 4); got != c.want {
			t.Errorf("%s %s: %+v", c.tool, c.model, got)
		}
	}
}
