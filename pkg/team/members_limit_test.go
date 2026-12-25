// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentpool"
	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

// A-149: team show and --json carry the active stopped state from
// room.PeekMembers() even for a pool-leased member.
func TestShowMembersCarriesLimitStop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", filepath.Join(home, ".bashy"))

	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "yara-lim", Nick: "Yara", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	dir, err := agentpool.DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"bindings":["yara-lim"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := agentpool.Session{
		ID:       "sess-lim-1",
		Agent:    dispatch.Agent{Name: "yara-lim", Nick: "Yara", Tool: "claude", Model: "m1"},
		State:    "leased",
		Lease:    "held-tok",
		Holder:   "lead-session",
		LeasedAt: time.Now().Add(-5 * time.Minute),
		Request:  &agentpool.Request{Role: "worker", Task: "Build report"},
	}
	status := map[string]any{"sessions": []agentpool.Session{sess}}
	b, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "status.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	reset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute)
	card := room.Card{ID: "sess-lim-1", Member: "yara-lim", Tool: "claude", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(card); err != nil {
		t.Fatal(err)
	}
	stop := &room.TurnStop{
		State:  "limit",
		Reason: "Usage limit reached",
		Since:  time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second),
		Reset:  reset,
	}
	if err := room.SetTurn(card, stop); err != nil {
		t.Fatal(err)
	}

	rows, err := members(graph{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 member row, got %d: %+v", len(rows), rows)
	}
	m := rows[0]
	if m.Turn == nil || m.Turn.State != "limit" || m.Turn.Reason != "Usage limit reached" || !m.Turn.Reset.Equal(reset) {
		t.Fatalf("expected Turn limit stop preserved on team.Member, got %+v", m.Turn)
	}
	if line := m.line(); !strings.Contains(line, "stopped (limit)") {
		t.Fatalf("expected team show line to include stopped (limit), got %q", line)
	}
}
