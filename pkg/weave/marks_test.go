package weave

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/otelquery"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// W1 (S914 a64dc1437815): against a recorded board the marks equal a hand
// count, from events, and from the files when the window has no events.
func TestBoardMarksEqualHandCount(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	closed := func(d time.Duration) *time.Time { c := ago(d); return &c }
	store := todopkg.RepoStore(repo)
	for _, it := range []*issue.Issue{
		{ID: "aaaaaaaa0001", Title: "a", Kind: "story", Status: todopkg.StatusDone, SprintID: "u1", Created: ago(2 * time.Hour), Closed: closed(time.Hour)},
		{ID: "bbbbbbbb0002", Title: "b", Kind: "bug", Status: todopkg.StatusDone, SprintID: "u1", Created: ago(72 * time.Hour), Closed: closed(2 * time.Hour)},
		{ID: "cccccccc0003", Title: "c", Kind: "story", Status: todopkg.StatusSubmitted, SprintID: "u1", Created: ago(5 * time.Hour)},
		{ID: "dddddddd0004", Title: "d", Kind: "story", Status: todopkg.StatusReady, SprintID: "u1", Created: ago(30 * time.Minute)},
		{ID: "eeeeeeee0005", Title: "e", Kind: "story", Status: todopkg.StatusReady, SprintID: "u2", Created: ago(240 * time.Hour)},
		{ID: "ffffffff0006", Title: "f", Kind: "task", Status: todopkg.StatusTodo, Created: ago(48 * time.Hour)},
		{ID: "999999990007", Title: "g", Kind: "story", Status: todopkg.StatusDone, SprintID: "u1", Created: ago(240 * time.Hour), Closed: closed(72 * time.Hour)},
	} {
		if _, err := store.Save(it); err != nil {
			t.Fatal(err)
		}
	}
	thread := []weaveComment{
		{Kind: "decision", At: ago(72 * time.Hour), Body: "mgr accepted story 99999999: old"},
		{Kind: "submit", At: ago(4 * time.Hour), Body: "w submitted story cccccccc for merge/closure"},
		{Kind: "submit", At: ago(3 * time.Hour), Body: "w submitted story aaaaaaaa for merge/closure"},
		{Kind: "decision", At: ago(time.Hour), Body: "mgr accepted story aaaaaaaa: ok"},
		{Kind: "decision", At: ago(2 * time.Hour), Body: "mgr accepted story bbbbbbbb: ok"},
	}
	board := &weaveQueue{Stories: []*weaveStory{
		{ID: 1, UUID: "u1", Column: "doing", StoryRoots: []string{repo}, Thread: thread},
		{ID: 2, UUID: "u2", Column: "done", StoryRoots: []string{repo}},
	}}
	want := otelquery.Marks{Delivered: 1, Opened: 3, Closed: 2, OpenInSprints: 2, OpenSprints: 1,
		OldestSubmitted: "cccccccc", OldestSubmittedAgeMS: (4 * time.Hour).Milliseconds(), Source: otelquery.MarksFromEvents}
	got, err := boardMarks(board, ago(24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("marks from events = %+v\nwant %+v", got, want)
	}

	board.Stories[0].Thread = nil
	got, err = boardMarks(board, ago(24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	want.Source, want.OldestSubmittedAgeMS = otelquery.MarksFromFiles, (5 * time.Hour).Milliseconds()
	got.Message = ""
	if got != want {
		t.Fatalf("marks from files = %+v\nwant %+v", got, want)
	}
}
