package board

import (
	"strings"
	"testing"
	"time"
)

// Sprint 908: the board counts ready and submitted stories, read from state,
// and shows how long the oldest submitted story has waited.
func TestBoardCountsReadyAndSubmitted(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	oldest, recent := now.Add(-2*time.Hour), now.Add(-10*time.Minute)
	b := &Board{
		Sprints: []Sprint{{ID: 908, Column: "doing", UpdatedAt: now}},
		Todos: []Todo{
			{ID: "a", Status: "todo", SprintID: 908},
			{ID: "b", Status: "ready", SprintID: 908},
			{ID: "c", Status: "submitted", SprintID: 908, Submitted: &recent},
			{ID: "d", Status: "submitted", SprintID: 908, Submitted: &oldest},
			{ID: "e", Status: "done", SprintID: 908},
		},
	}
	b.finalize(now)
	s := b.Summary
	if s.StoryTodo != 1 || s.StoryReady != 1 || s.StorySubmitted != 2 || s.OldestSubmittedSeconds != int64((2*time.Hour).Seconds()) {
		t.Fatalf("summary: %+v", s)
	}
	sp := b.Sprints[0]
	if sp.StoryOpen != 4 || sp.StoryClosed != 1 || sp.StoryReady != 1 || sp.StorySubmitted != 2 {
		t.Fatalf("sprint counts: %+v", sp)
	}
	if b.Rollup.ByState["ready"] != 1 || b.Rollup.ByState["submitted"] != 2 {
		t.Fatalf("rollup: %+v", b.Rollup.ByState)
	}
	raw, err := TerminalRenderer{}.Render(b, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if text := string(raw); !strings.Contains(text, "1 ready · 2 submitted (oldest") {
		t.Fatalf("text view missing counts:\n%s", raw)
	}
}
