package board

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/weave"
)

func TestWorkPanelHandoffAndSubmission(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("BASHY_SPRINT_DIR", dir)
	const queue = `{"stories":[{"id":7,"title":"Feature","column":"backlog","owner":"lead","reviewer":"judge","thread":[
        {"kind":"stage","at":"2026-01-01T10:00:00Z","author":"lead","body":"handoff to builder: work"},
        {"kind":"stage","at":"2026-01-01T10:00:00Z","author":"lead","body":"handed off — released conductor lease"},
        {"kind":"submit","at":"2026-01-01T10:01:00Z","author":"worker","story_id":"abc123456789","body":"submitted"},
        {"kind":"instruct","author":"lead","body":"worker rejected story abc12345"}
    ]}]}`
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), []byte(queue), 0600); err != nil {
		t.Fatal(err)
	}
	b := &Board{GeneratedAt: time.Date(2026, 1, 1, 10, 2, 0, 0, time.UTC), Todos: []Todo{{ID: "abc123456789", Title: "Task", SprintID: 7, Status: "assigned", Assignee: "worker"}}}
	if err := NewSprintSource().Load(t.Context(), b, Options{Now: b.GeneratedAt}); err != nil {
		t.Fatal(err)
	}
	rows := workPanel().Build(b).Rows
	if len(rows) != 2 || !slices.Equal(rows[0], []string{"#7", "Feature", "lead", "builder", "judge", "handed off", "120", "manager", "7"}) ||
		!slices.Equal(rows[1], []string{"abc123456789", "Task", "lead", "builder", "judge", "submitted", "60", "reviewer", "7"}) {
		t.Fatalf("rows: %v", rows)
	}
	for name, want := range map[string]string{"lead": "supervisor", "builder": "manager", "judge": "reviewer", "worker": "worker"} {
		if role, n := sessionRole(b, name); role != want || n != 7 {
			t.Errorf("%s got %s on %d", name, role, n)
		}
	}
	s := &b.Sprints[0]
	s.Column, s.LeaseHolder, s.leaseInstance = "doing", "builder", "instance-id"
	s.thread = append(s.thread, weave.SprintThreadEntry{Kind: "stage", Author: "builder", Body: "took conductor lease (was unclaimed)"}, weave.SprintThreadEntry{Kind: "decision", Author: "judge", Body: "judge rejected story abc12345: revise"})
	if role, n := sessionRole(b, "instance:instance-id"); role != "manager" || n != 7 {
		t.Fatalf("lease role %q on %d", role, n)
	}
	rows = workPanel().Build(b).Rows
	if rows[0][5] != "working" || rows[1][5] != "working" || rows[1][7] != "nobody" {
		t.Fatalf("after rejection: %v", rows)
	}
}

func TestWorkPanelBlocked(t *testing.T) {
	now := time.Now()
	b := &Board{GeneratedAt: now, Sprints: []Sprint{{ID: 7, Column: "doing", thread: []weave.SprintThreadEntry{
		{Kind: "blocker", Body: "gate unavailable", At: now.Add(-time.Minute)},
		{Kind: "note", Body: "still waiting", At: now},
	}}}}
	rows := workPanel().Build(b).Rows
	if len(rows) != 1 || !slices.Equal(rows[0][5:8], []string{"blocked", "60", "supervisor"}) {
		t.Fatalf("blocked rows %v", rows)
	}
	b.Sprints[0].thread = append(b.Sprints[0].thread, weave.SprintThreadEntry{Kind: "system", Author: "worker", Body: "worker claimed story abc12345 — work", At: now})
	if rows = workPanel().Build(b).Rows; rows[0][5] != "working" {
		t.Fatalf("resumed rows %v", rows)
	}
}
