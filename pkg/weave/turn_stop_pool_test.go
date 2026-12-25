// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package weave

import (
	"testing"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/room"
)

// A-151: when a pool-leased member hits a turn stop with no sprint lease
// naming it, turnBrief falls back to the pool session holder so the once-per-
// stop notice reaches the one who started it.
func TestTurnBriefFallsBackToPoolHolder(t *testing.T) {
	sessions := []agentpool.Session{
		{
			ID:     "sess-lim-1",
			Agent:  dispatch.Agent{Name: "yara-lim", Tool: "claude"},
			State:  "leased",
			Lease:  "held-tok",
			Holder: "lead-session",
		},
	}
	card := room.Card{ID: "sess-lim-1", Member: "yara-lim", Tool: "claude"}
	got := poolTurnBrief(sessions, card)
	if got.Supervisor != "lead-session" {
		t.Fatalf("poolTurnBrief Supervisor = %q, want %q", got.Supervisor, "lead-session")
	}

	// Unleased or non-matching session returns empty.
	unleased := []agentpool.Session{{ID: "sess-lim-1", Agent: dispatch.Agent{Name: "yara-lim"}, Lease: "", Holder: "lead-session"}}
	if got := poolTurnBrief(unleased, card); got.Supervisor != "" {
		t.Fatalf("expected empty supervisor for unleased session, got %+v", got)
	}
}
