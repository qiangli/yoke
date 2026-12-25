// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
)

// A-140: fleet pool lease --task TEXT keeps one short line with the session;
// team show and its --json give it as `task` and since when as `since`.
func TestShowMembersTaskAndSince(t *testing.T) {
	fixture(t)
	home := os.Getenv("BASHY_HOME")
	dir := filepath.Join(home, "fleet", "pool")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cat := fleet.New()
	if err := cat.SaveAgent(fleet.Agent{Name: "yara-task", Nick: "Yara", Tool: "claude", Model: "m1"}); err != nil {
		t.Fatal(err)
	}
	since := time.Date(2026, 12, 24, 14, 5, 0, 0, time.UTC)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"bindings":["yara-task"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(map[string]any{
		"sessions": []map[string]any{
			{
				"id":        "pool-task-1",
				"agent":     map[string]any{"name": "yara-task"},
				"state":     "leased",
				"lease":     "SECRET-LEASE-TOKEN",
				"leased_at": since,
				"request": map[string]any{
					"band": 4, "repo": "x", "role": "worker", "task": "Fix the checkout bug",
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}

	out := run(t, "show", "--json")
	var rec struct {
		Members []Member `json:"members"`
	}
	if err := json.Unmarshal([]byte(out), &rec); err != nil {
		t.Fatal(err)
	}
	if len(rec.Members) != 1 {
		t.Fatalf("expected 1 member, got %+v", rec.Members)
	}
	m := rec.Members[0]
	if m.Task != "Fix the checkout bug" {
		t.Fatalf("expected task 'Fix the checkout bug', got %q", m.Task)
	}
	if !m.Since.Equal(since) {
		t.Fatalf("expected since %v, got %v", since, m.Since)
	}
}
