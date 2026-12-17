// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package weave

import (
	"slices"
	"testing"

	"github.com/qiangli/yoke/pkg/atlas"
)

// `sprint start --instruction` launches the manager's session, so the gate
// must see that session's effects and ask the owner before anything runs.
// Read as plain `sprint`, the call passed the gate and the launch was refused
// one level down, with a fix the caller could not run.
func TestGatewaySprintStartWithInstructionIsGated(t *testing.T) {
	run := func(argv ...string) (effects, gated []string) {
		t.Helper()
		var d gatewayDirective
		d.Verb = "run"
		d.Args.Argv = argv
		effects, gated, err := gatewayRunEffects(d)
		if err != nil {
			t.Fatalf("%v: %v", argv, err)
		}
		return effects, gated
	}
	for _, argv := range [][]string{
		{"sprint", "start", "5", "--owner", "X", "--instruction", "go"},
		{"sprint", "start", "5", "--owner", "X", "--instruction=go"},
	} {
		effects, gated := run(argv...)
		if !slices.Contains(effects, atlas.EffExec) || !slices.Contains(effects, atlas.EffSpend) {
			t.Errorf("%v: effects = %v, want exec and spend", argv, effects)
		}
		if !slices.Contains(gated, atlas.EffSpend) {
			t.Errorf("%v: gated = %v, want spend held for the owner's approval", argv, gated)
		}
	}
	entry, ok := atlas.Lookup("sprint")
	if !ok {
		t.Fatal("sprint is not in the atlas")
	}
	for _, argv := range [][]string{
		{"sprint", "start", "5", "--owner", "X"},
		{"sprint", "take", "5", "--owner", "X"},
	} {
		effects, _ := run(argv...)
		if want := atlas.NarrowEffects(argv, entry.Effects); !slices.Equal(effects, want) {
			t.Errorf("%v: effects = %v, want unchanged %v", argv, effects, want)
		}
	}
}
