package issue

import (
	"context"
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
	if !strings.HasPrefix(item.Body, "seen 2 times, last at ") ||
		!strings.Contains(item.Body, "<<<REQUEST\nFailed\nREQUEST\\>>>\nSprint: #812\nStill inside\nREQUEST>>>") ||
		!strings.Contains(item.Body, `Tier: "owner"`) || !strings.Contains(item.Body, `Ref: "inc-1"`) {
		t.Fatalf("unexpected body: %q", item.Body)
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
