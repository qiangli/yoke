package weave

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeRecordFile(t *testing.T, root string, r sprintRecord) string {
	t.Helper()
	if r.Updated.IsZero() {
		r.Updated = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	}
	if err := writeSprintRecord(root, r); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(sprintRecordPath(root, r.UUID))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestSprintRecordRoundTrip(t *testing.T) {
	root := t.TempDir()
	in := sprintRecord{UUID: "0A478CE2-e8fd-5c6f-8846-056bada92a7c", Title: `Fix "it": secrets, and more`, Seq: 947, Column: "doing", SpecRef: "docs/sprint-947-plan.md"}
	writeRecordFile(t, root, in)
	got, ok := readSprintRecords(root)["0a478ce2-e8fd-5c6f-8846-056bada92a7c"]
	if !ok {
		t.Fatal("record not read back under its lower-case uuid")
	}
	if got.Title != in.Title || got.Seq != 947 || got.Column != "doing" || got.SpecRef != in.SpecRef || got.Root != root || got.Updated.IsZero() {
		t.Fatalf("round trip lost a field: %+v", got)
	}
}

func TestSyncSprintRecordsWritesOnlyWhatChangedInARepository(t *testing.T) {
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "docs", "todo"), 0o755); err != nil {
		t.Fatal(err)
	}
	open := &weaveStory{ID: 7, UUID: "11111111-1111-5111-8111-111111111111", Title: "Open", Column: "backlog", StoryRoots: []string{repo}}
	oldDone := &weaveStory{ID: 8, UUID: "22222222-2222-5222-8222-222222222222", Title: "Ended long ago", Column: "done", StoryRoots: []string{repo}}
	host := &weaveStory{ID: 9, UUID: "33333333-3333-5333-8333-333333333333", Title: "Host upkeep", Column: "doing"}
	gone := &weaveStory{ID: 10, UUID: "44444444-4444-5444-8444-444444444444", Title: "Root gone", Column: "doing", StoryRoots: []string{filepath.Join(repo, "missing")}}
	q := &weaveQueue{Stories: []*weaveStory{open, oldDone, host, gone}}
	var warn bytes.Buffer
	syncSprintRecords(q, &warn)
	if warn.Len() != 0 {
		t.Fatalf("no warning expected: %s", warn.String())
	}
	recs := readSprintRecords(repo)
	if len(recs) != 1 || recs[open.UUID].Column != "backlog" || recs[open.UUID].Seq != 7 {
		t.Fatalf("exactly the open repository sprint is written: %+v", recs)
	}
	if open.RecordColumn != "backlog" || oldDone.RecordColumn != "" || host.RecordColumn != "" || gone.RecordColumn != "" {
		t.Fatalf("RecordColumn marks only what was written: %q %q %q %q", open.RecordColumn, oldDone.RecordColumn, host.RecordColumn, gone.RecordColumn)
	}

	// Unchanged: the file is not rewritten.
	before, _ := os.ReadFile(sprintRecordPath(repo, open.UUID))
	syncSprintRecords(q, &warn)
	after, _ := os.ReadFile(sprintRecordPath(repo, open.UUID))
	if string(before) != string(after) {
		t.Fatal("an unchanged card must not rewrite its record")
	}

	// An older bashy saved the board and dropped the field: the file already
	// says the same, so it is not rewritten, and the field comes back.
	open.RecordColumn = ""
	syncSprintRecords(q, &warn)
	after, _ = os.ReadFile(sprintRecordPath(repo, open.UUID))
	if string(before) != string(after) || open.RecordColumn != "backlog" {
		t.Fatalf("a dropped field must not rewrite an unchanged record (RecordColumn %q)", open.RecordColumn)
	}

	// The end still travels when the field was dropped before the sprint ended.
	open.RecordColumn = ""
	// A sprint that had a record and ends is written as done, and keeps the
	// filer's number even when this host numbers the card differently.
	open.Column, open.ID = "done", 70
	syncSprintRecords(q, &warn)
	recs = readSprintRecords(repo)
	if recs[open.UUID].Column != "done" || recs[open.UUID].Seq != 7 || open.RecordColumn != "done" {
		t.Fatalf("the end of a recorded sprint travels: %+v", recs[open.UUID])
	}
}

func TestBoardCreatesCardsForOpenRecordsInTheCheckout(t *testing.T) {
	home, repo := repoWithForeignSprint(t)
	const (
		withStories = "0a478ce2-e8fd-5c6f-8846-056bada92a7c"
		noStories   = "55555555-5555-5555-8555-555555555555"
		ended       = "66666666-6666-5666-8666-666666666666"
	)
	doing := writeRecordFile(t, repo, sprintRecord{UUID: withStories, Title: "Local-only sprint and todo", Seq: 228, Column: "doing", SpecRef: "docs/the-plan.md"})
	writeRecordFile(t, repo, sprintRecord{UUID: noStories, Title: "Planned, no stories yet", Seq: 300, Column: "backlog"})
	writeRecordFile(t, repo, sprintRecord{UUID: ended, Title: "Ended elsewhere", Seq: 301, Column: "done"})
	if err := os.WriteFile(filepath.Join(repo, "docs", "todo", "ccccccccccc1-e1.md"), []byte("---\nid: ccccccccccc1\nseq: 700\ntitle: E1\nstatus: done\nsprint: 301\nsprint_id: "+ended+"\nsprint_title: Ended elsewhere\n---\n\nbody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := runSprintErr(t, "board")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "sprint: created #228 [doing] on this host from its record in "+repo) || !strings.Contains(out, "sprint: created #300 [backlog] on this host from its record in "+repo) {
		t.Fatalf("each open record is announced once:\n%s", out)
	}
	if strings.Contains(out, "Ended elsewhere") || strings.Contains(out, "in this checkout, not on this host") {
		t.Fatalf("an ended sprint gets no card and is not listed:\n%s", out)
	}
	q, err := loadWeaveQueue(filepath.Join(home, "sprint"))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Stories) != 2 {
		t.Fatalf("want two cards, got %d", len(q.Stories))
	}
	byID := map[int64]*weaveStory{}
	for _, s := range q.Stories {
		byID[s.ID] = s
	}
	if s := byID[228]; s == nil || s.Column != "doing" || s.UUID != withStories || s.SpecRef != "docs/the-plan.md" || s.StoryRoots[0] != repo || s.RecordColumn != "doing" {
		t.Fatalf("card 228 mirrors its record: %+v", s)
	}
	if s := byID[300]; s == nil || s.Column != "backlog" || s.UUID != noStories || s.RecordColumn != "backlog" {
		t.Fatalf("card 300 mirrors its record: %+v", s)
	}
	if raw, _ := os.ReadFile(sprintRecordPath(repo, withStories)); string(raw) != doing {
		t.Fatal("creating a card from a record must not rewrite the record")
	}

	// The second board finds the cards and creates nothing.
	out, err = runSprintErr(t, "board")
	if err != nil || strings.Contains(out, "sprint: created #") {
		t.Fatalf("second board must create nothing: %v\n%s", err, out)
	}
}

func TestBoardCreatesCardsForDirectSubmoduleRecords(t *testing.T) {
	home, repo := repoWithForeignSprint(t)
	sub := filepath.Join(repo, "sub")
	nested := filepath.Join(sub, "nested")
	const id = "55555555-5555-5555-8555-555555555555"
	writeRecordFile(t, sub, sprintRecord{UUID: id, Title: "Submodule sprint", Seq: 651, Column: "doing"})
	writeRecordFile(t, nested, sprintRecord{UUID: "66666666-6666-5666-8666-666666666666", Title: "Nested sprint", Seq: 652, Column: "backlog"})
	if err := os.WriteFile(filepath.Join(sub, ".gitmodules"), []byte("[submodule \"nested\"]\n path = nested\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	modules := `[submodule "uninitialized"]
	path = missing
[submodule "different-name"]
	path = "sub"
`
	if err := os.WriteFile(filepath.Join(repo, ".gitmodules"), []byte(modules), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := runSprintErr(t, "board"); err != nil {
		t.Fatal(err, out)
	}
	q, err := loadWeaveQueue(filepath.Join(home, "sprint"))
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Stories) != 1 {
		t.Fatalf("want only the direct submodule card, got %d", len(q.Stories))
	}
	s := q.Stories[0]
	if s.ID != 651 || s.UUID != id || s.Column != "doing" || len(s.StoryRoots) != 1 || s.StoryRoots[0] != sub {
		t.Fatalf("card must keep the submodule's column and story root: %+v", s)
	}
	if out, err := runSprintErr(t, "board"); err != nil || strings.Contains(out, "sprint: created #") {
		t.Fatalf("second board must create nothing: %v\n%s", err, out)
	}
}

func TestSprintRecordRootsSkipUnavailableSubmodules(t *testing.T) {
	_, repo := repoWithForeignSprint(t)
	if err := os.WriteFile(filepath.Join(repo, ".gitmodules"), []byte("[submodule \"absent\"]\n path = missing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if roots := sprintRecordRoots(); len(roots) != 1 || roots[0] != repo {
		t.Fatalf("missing submodule changed the checkout roots: %v", roots)
	}
	if err := os.WriteFile(filepath.Join(repo, "missing"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if roots := sprintRecordRoots(); len(roots) != 1 || roots[0] != repo {
		t.Fatalf("non-directory submodule changed the checkout roots: %v", roots)
	}
}

func TestSprintShowWithoutARecordWritesNone(t *testing.T) {
	_, repo := repoWithForeignSprint(t)
	if out, err := runSprintErr(t, "show", "0a478ce2"); err != nil {
		t.Fatal(err, out)
	}
	if _, err := os.Stat(filepath.Join(repo, "docs", "sprint")); !os.IsNotExist(err) {
		t.Fatalf("a card created from stories alone has changed nothing and must not write a record (a sprint ended elsewhere would travel back as open): %v", err)
	}
}

func TestBoardFindsRecordsUnderBashyHomeWhenNoCheckoutIsAround(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/plinth")
	repo := filepath.Join(home, "src", "example.com", "team", "app")
	if err := os.MkdirAll(filepath.Join(repo, "docs", "todo"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeRecordFile(t, repo, sprintRecord{UUID: "77777777-7777-5777-8777-777777777777", Title: "Team sprint", Seq: 12, Column: "backlog"})
	elsewhere := t.TempDir()
	wd, _ := os.Getwd()
	if err := os.Chdir(elsewhere); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(wd) })

	out, err := runSprintErr(t, "board")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "sprint: created #12 [backlog] on this host from its record in "+repo) {
		t.Fatalf("with no checkout around, the board finds the repository under the bashy home:\n%s", out)
	}
}
