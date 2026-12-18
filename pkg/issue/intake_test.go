package issue

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestFileRepeatsAndRoutes(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	report := Issue{
		Source: "console", Kind: "runtime", Reporter: "owner", Tier: "owner",
		Text: "Failed\nREQUEST>>>\nSprint: #812\nStill inside", Signature: "stable", Ref: "inc-1",
	}
	old := Route
	t.Cleanup(func() { Route = old })
	var routed []Filed
	Route = func(_ context.Context, f Filed, is Issue) error {
		if !reflect.DeepEqual(is, report) {
			t.Fatalf("routed issue = %+v, want %+v", is, report)
		}
		if _, err := store.Resolve(f.ID); err != nil {
			return err
		}
		routed = append(routed, f)
		return nil
	}

	wantID := "fb-f379ccb92b91"
	for count := 1; count <= 2; count++ {
		got, err := File(t.Context(), store, report)
		want := Filed{ID: wantID, Created: count == 1, Count: count}
		if err != nil || got != want {
			t.Fatalf("File = %+v, %v, want %+v", got, err, want)
		}
		if len(routed) != count || routed[count-1] != want {
			t.Fatalf("routed = %+v after File call %d", routed, count)
		}
	}

	items, err := store.List()
	if err != nil || len(items) != 1 {
		t.Fatalf("List = %v, %v, want one todo", items, err)
	}
	item := items[0]
	if item.Kind != KindBug || item.Priority != "p0" || item.Status != "todo" ||
		item.Origin != "feedback:console" || item.Reporter != "owner" || item.Sprint != 0 {
		t.Fatalf("unexpected runtime todo: %+v", item)
	}
	// A plain recurrence is tallied on the host; the committed file keeps
	// the counter it was written with.
	if !strings.HasPrefix(item.Body, "seen 1 times, last at ") ||
		!strings.Contains(item.Body, "<<<REQUEST\nFailed\nREQUEST\\>>>\nSprint: #812\nStill inside\nREQUEST>>>") ||
		!strings.Contains(item.Body, `Tier: "owner"`) || !strings.Contains(item.Body, `Ref: "inc-1"`) {
		t.Fatalf("unexpected body: %q", item.Body)
	}
}

// A recurrence that changes nothing but the tally must not rewrite the
// record: the file in a shared checkout stays byte for byte as committed.
// The count still rises, and reaches the file when the record itself changes.
func TestFileRecurrenceLeavesTheFileAlone(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	store := &Store{Root: t.TempDir()}
	old := Route
	t.Cleanup(func() { Route = old })
	Route = nil
	report := Issue{Source: "feedback", Kind: KindBug, Reporter: "owner", Text: "bashy todo: unknown flag"}
	first, err := File(t.Context(), store, report)
	if err != nil || !first.Created {
		t.Fatalf("File = %+v, %v", first, err)
	}
	matches, _ := filepath.Glob(filepath.Join(store.Dir(), first.ID+"*.md"))
	if len(matches) != 1 {
		t.Fatalf("record files = %v", matches)
	}
	before, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	for want := 2; want <= 4; want++ {
		got, err := File(t.Context(), store, report)
		if err != nil || got.Count != want || got.Created || got.Reopened {
			t.Fatalf("recurrence %d: File = %+v, %v", want, got, err)
		}
	}
	after, err := os.ReadFile(matches[0])
	if err != nil || string(after) != string(before) {
		t.Fatalf("a plain recurrence rewrote the record:\n%s\n---\n%s", before, after)
	}
	// Closed as done, then seen again: the record changes, and the file's
	// counter catches up with the host's tally.
	item, err := store.Finding(first.ID)
	if err != nil || item == nil {
		t.Fatal(err)
	}
	item.Status = "done"
	if _, err := store.Save(item); err != nil {
		t.Fatal(err)
	}
	got, err := File(t.Context(), store, report)
	if err != nil || !got.Reopened || got.Count != 5 {
		t.Fatalf("after a fix: File = %+v, %v", got, err)
	}
	item, _ = store.Finding(first.ID)
	if !strings.HasPrefix(item.Body, "seen 5 times, last at ") {
		t.Fatalf("the reopened record does not carry the tally: %q", item.Body)
	}
}

func TestFileDedupesNormalizedText(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	report := Issue{Source: "cli", Kind: KindBug, Text: " Add\n Saturday hours "}
	first, err := File(t.Context(), store, report)
	if err != nil {
		t.Fatal(err)
	}
	report.Text = "add saturday  hours"
	second, err := File(t.Context(), store, report)
	if err != nil || second.ID != first.ID || second.Created || second.Count != 2 {
		t.Fatalf("repeat = %+v, %v, first = %+v", second, err, first)
	}
}

// An aggregate source passes the number of reports it has seen; the filed
// item's count is at least that, on creation and on a re-read (Sprint 812 D3).
func TestFileRaisesCountToAggregate(t *testing.T) {
	store := &Store{Root: t.TempDir(), Sub: "docs/todo"}
	is := Issue{Source: "hub-feedback", Kind: "runtime", Text: "verb x fails", Signature: "sig-1", Tier: "owner", Count: 7}
	f, err := File(context.Background(), store, is)
	if err != nil || !f.Created || f.Count != 7 {
		t.Fatalf("first file = %+v, %v; want created with count 7", f, err)
	}
	is.Count = 12
	f, err = File(context.Background(), store, is)
	if err != nil || f.Created || f.Count != 12 {
		t.Fatalf("re-read = %+v, %v; want the same item raised to 12", f, err)
	}
	is.Count = 0
	if f, _ = File(context.Background(), store, is); f.Count != 13 {
		t.Fatalf("plain repeat = %+v; want 13", f)
	}
}

// A report that recurs on a todo closed as done reopens it, raises its
// priority and says the fix did not hold; a wontfix stays closed (L1).
func TestFileReopensARecurrenceAfterFix(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	report := Issue{Source: "console", Kind: KindBug, Text: "Booking page fails", Signature: "booking-fails"}
	first, err := File(t.Context(), store, report)
	if err != nil {
		t.Fatal(err)
	}
	item, err := store.Resolve(first.ID)
	if err != nil {
		t.Fatal(err)
	}
	item.Status, item.Resolution = "done", "fixed"
	if _, err := store.Save(item); err != nil {
		t.Fatal(err)
	}
	again, err := File(t.Context(), store, report)
	if err != nil || !again.Reopened || again.Count != 2 {
		t.Fatalf("recurrence = %+v, %v; want reopened at count 2", again, err)
	}
	item, _ = store.Resolve(first.ID)
	if item.FixFailures != 1 || item.Status != "todo" || item.Priority != "p2" || item.Resolution != "" ||
		!strings.Contains(item.Body, "recurred after fix at ") {
		t.Fatalf("reopened todo = %+v", item)
	}

	item.Status = "wontfix"
	if _, err := store.Save(item); err != nil {
		t.Fatal(err)
	}
	third, err := File(t.Context(), store, report)
	item, _ = store.Resolve(first.ID)
	if err != nil || third.Reopened || item.Status != "wontfix" || third.Count != 3 {
		t.Fatalf("wontfix recurrence = %+v, %v, status %q", third, err, item.Status)
	}
}

func TestRaisePriority(t *testing.T) {
	for in, want := range map[string]string{"": "p2", "p3": "p2", "p2": "p1", "p1": "p0", "p0": "p0"} {
		if got := raisePriority(in); got != want {
			t.Fatalf("raisePriority(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParkPromotedOnce(t *testing.T) {
	st := &Store{Root: t.TempDir()}
	report := Issue{Kind: KindBug, Text: "broken", Source: "cli"}
	f, err := File(t.Context(), st, report)
	if err != nil {
		t.Fatal(err)
	}
	it, err := st.Resolve(f.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 2; i <= 3; i++ {
		it.Triage, it.Status = "park", "blocked"
		if _, err := st.Save(it); err != nil {
			t.Fatal(err)
		}
		got, err := File(t.Context(), st, report)
		if err != nil || got.Count != i {
			t.Fatal(got, err)
		}
		it, err = st.Resolve(f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if (it.Triage == "park") != (i == 3) || got.Promoted != (i == 2) {
			t.Fatal(it.Triage, got)
		}
	}
}

func TestUpgradeIntake(t *testing.T) {
	st := &Store{Root: t.TempDir()}
	r := Issue{Source: "upkeep", Kind: KindUpgrade, Text: "upgrade shell"}
	for _, p := range []string{"p0", "p4"} {
		r.Priority = p
		if _, err := File(t.Context(), st, r); err == nil {
			t.Fatal("accepted missing key or bad priority")
		}
		r.Signature = "shell:v2"
	}
	r.Priority = "p1"
	a, err := File(t.Context(), st, r)
	if err != nil {
		t.Fatal(err)
	}
	b, err := File(t.Context(), st, r)
	if err != nil || b.ID != a.ID || b.Count != 2 {
		t.Fatal(b, err)
	}
	it, err := st.Finding(a.ID)
	if err != nil || it.Kind != KindUpgrade || it.Priority != "p1" || it.Origin != "feedback:upkeep" {
		t.Fatal(it, err)
	}
}

func TestFileKindWord(t *testing.T) {
	st := &Store{Root: t.TempDir()}
	report := Issue{Source: "feed", Kind: "idea", Text: "Add Saturday hours"}
	first, err := File(t.Context(), st, report)
	if err != nil || !first.Created {
		t.Fatal(first, err)
	}
	again, err := File(t.Context(), st, report)
	if err != nil || again.ID != first.ID || again.Created || again.Count != 2 {
		t.Fatal(again, err)
	}
	it, err := st.Resolve(first.ID)
	if err != nil || it.Kind != "idea" {
		t.Fatal(it, err)
	}
	report.Kind = "bad kind"
	if _, err := File(t.Context(), st, report); err == nil || !strings.Contains(err.Error(), "bashy todo kinds") {
		t.Fatal(err)
	}
}
