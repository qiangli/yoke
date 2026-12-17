package weave

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func intakeHostItems(t *testing.T) []string {
	t.Helper()
	store, _, err := todopkg.ResolveStore(todopkg.DefaultOwner, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		out = append(out, it.Origin+" "+it.Body+" "+it.Title)
	}
	return out
}

func countOrigin(t *testing.T, origin string) int {
	t.Helper()
	store, _, err := todopkg.ResolveStore(todopkg.DefaultOwner, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items {
		if it.Origin == origin {
			n++
		}
	}
	return n
}

func TestStalledSprintFilesExactlyOneStallItem(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(f.home, ".bashy", "todo"))
	last := time.Now().Add(-2 * time.Hour)
	if err := NotifySessionStall(1, "sess-1", last); err != nil {
		t.Fatal(err)
	}
	if got := countOrigin(t, "feedback:stall"); got != 1 {
		t.Fatalf("stall items = %d, want 1; items=%v", got, intakeHostItems(t))
	}
	for _, s := range intakeHostItems(t) {
		if strings.Contains(s, "feedback:stall") && !strings.Contains(s, "Sprint #1") {
			t.Fatalf("stall item does not name the sprint: %s", s)
		}
	}
	// Detecting it again adds none.
	if err := NotifySessionStall(1, "sess-1", last); err != nil {
		t.Fatal(err)
	}
	if got := countOrigin(t, "feedback:stall"); got != 1 {
		t.Fatalf("after second detection stall items = %d, want 1", got)
	}
}

func TestParkedSprintFilesOneStallItem(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(f.home, ".bashy", "todo"))
	// Park the sprint as abort/reap do: column backlog plus a parked note.
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.Column = "backlog"
		weaveStoryAppend(s, "steward", kindStage, "reaped and parked: stalled; parked in backlog")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := checkSilentSprintManagers(time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if got := countOrigin(t, "feedback:stall"); got != 1 {
		t.Fatalf("parked stall items = %d, want 1; items=%v", got, intakeHostItems(t))
	}
	// Detecting again adds none.
	if _, err := checkSilentSprintManagers(time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if got := countOrigin(t, "feedback:stall"); got != 1 {
		t.Fatalf("after second detection parked items = %d, want 1", got)
	}
}

func TestReviewRequestChangesFilesOneReviewItem(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(f.home, ".bashy", "todo"))
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--reviewer", "a-person", "--verdict", "request-changes"); err != nil {
		t.Fatalf("review-result: %v %s", err, stderr)
	}
	if got := countOrigin(t, "feedback:review"); got != 1 {
		t.Fatalf("review items = %d, want 1; items=%v", got, intakeHostItems(t))
	}
	joined := strings.Join(intakeHostItems(t), "\n")
	if !strings.Contains(joined, f.story.ID) {
		t.Fatalf("review item does not name the story %s: %s", f.story.ID, joined)
	}
}
