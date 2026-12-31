package board

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/room"
)

func TestSessionsPanelRoomIDsAndAssignments(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	dir := t.TempDir()
	log := filepath.Join(dir, "capture")
	if err := os.WriteFile(log, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	task := fmt.Sprintf("weave-4-%d", pid)
	for _, card := range []room.Card{
		{ID: "main", Tool: "codex", Mode: "interactive", LogPath: log, PID: pid},
		{ID: task, Mode: "weave", Task: "#4 build", Cwd: dir, PID: pid},
		{ID: "instance:abc", Nick: "review", Mode: "pool", Tool: "claude", Binding: "claude:/private/key=secret", PID: pid},
	} {
		if err := room.Join(card); err != nil {
			t.Fatal(err)
		}
	}
	b := &Board{
		Agents:  []Agent{{Name: "wren", Model: "example", Band: 4}, {Name: "main", Model: "example", Band: 4, Task: "planning", State: "conducting"}},
		Sprints: []Sprint{{ID: 12, Column: "doing", LeaseHolder: "main", Reviewer: "review"}},
		Runs:    []Run{{ID: 4, Workspace: "other", SprintID: 90}, {ID: 4, Workspace: dir, State: "working", SprintID: 12, Agent: "wren", Model: "another-model", Band: 3}},
	}
	cards, err := room.PeekMembers()
	if err != nil {
		t.Fatal(err)
	}
	b.dashboard.cards = cards
	v := sessionsPanel().Build(b)
	for _, badge := range v.Badges {
		if text := fmt.Sprintf("%+v", *badge); strings.Contains(text, "private") || strings.Contains(text, "abc") {
			t.Errorf("a badge shows an identifier: %s", text)
		}
	}
	// The run says another model than the member's own, so its level counts.
	if i := slices.IndexFunc(v.Rows, func(r []string) bool { return r[0] == task }); v.Badges[i].Level != 3 {
		t.Errorf("the level of the member's own model shows: %+v", *v.Badges[i])
	}
	rows := map[string][]string{}
	for _, row := range v.Rows {
		rows[row[0]] = row
	}
	if len(rows) != 3 || len(v.Rows) != 3 {
		t.Fatalf("rows %v", v.Rows)
	}
	if r := rows["main"]; len(r) != len(v.Columns) || !slices.Equal(r[1:9], []string{"codex", "example", "4", "interactive", "planning", "log-only", "12", "conducting"}) || r[10] != "true" || r[11] != "manager" {
		t.Fatalf("manager row %v", r)
	}
	if _, err := time.Parse(time.RFC3339, rows["main"][9]); err != nil {
		t.Fatal(err)
	}
	if r := rows[task]; len(r) != len(v.Columns) || r[7] != "12" || r[8] != "working" || r[10] != "false" || r[11] != "worker" {
		t.Fatalf("task row %v", r)
	}
	if r := rows["instance:abc"]; len(r) != len(v.Columns) || r[11] != "reviewer" || r[7] != "12" {
		t.Fatalf("instance row %v", r)
	}
}
