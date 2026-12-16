package todo

// Sprint: #301; Story: #959; Story-ID: cb38b7c214d0

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
)

func TestIsClosed(t *testing.T) {
	for status, want := range map[string]bool{
		StatusDone: true, StatusWontfix: true, issue.StatusClosed: true,
		StatusTodo: false, StatusAssigned: false, StatusDoing: false, StatusBlocked: false,
	} {
		if got := IsClosed(status); got != want {
			t.Errorf("IsClosed(%q) = %v, want %v", status, got, want)
		}
	}
}

// wontfix closes an item without a delivery: it stamps Closed like done, a
// sprint story may take it (no acceptance credit is claimed), a recurring
// item does not reopen on it, and it leaves the open list.
func TestWontfixClosesWithoutDelivery(t *testing.T) {
	t.Setenv("BASHY_TODO_DIR", t.TempDir())
	st, err := UserStore("steward")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Add(st, "not needed after all", "", "", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story, err := Add(st, "a sprint story dropped by decision", "", "", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story.Sprint = 301
	if _, err := st.Save(story); err != nil {
		t.Fatal(err)
	}
	if _, err := SetStatus(st, story.ID, StatusDone); err == nil {
		t.Fatal("done on a sprint story must still go through sprint accept")
	}
	recurring, err := Add(st, "weekly thing retired", "", "", nil, "weekly", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range []*issue.Issue{plain, story, recurring} {
		got, err := SetStatus(st, it.ID, StatusWontfix)
		if err != nil {
			t.Fatalf("%s: %v", it.Title, err)
		}
		if got.Status != StatusWontfix || got.Closed == nil {
			t.Fatalf("%s: status %q closed %v, want wontfix + a close stamp", it.Title, got.Status, got.Closed)
		}
	}
	if IsOverdue(plain) {
		t.Fatal("a wontfix item is never overdue")
	}
	reopened, err := SetStatus(st, plain.ID, StatusTodo)
	if err != nil || reopened.Closed != nil {
		t.Fatalf("reopen: %v, closed %v", err, reopened.Closed)
	}
}

// A won't-fix is a decision and carries its reason (owner, 2026-12-16): the
// status command refuses it without one and names the command to run, the
// reason lands in the item's notes, no other status takes the flag, and a
// deferred item still reopens with a plain status change.
func TestWontfixNeedsAReason(t *testing.T) {
	isolatedHome(t)
	if out, err := runTodo(t, "add", "maybe later", "--no-sprint", "--note", "first note"); err != nil {
		t.Fatalf("todo add: %v\n%s", err, out)
	}
	st, err := UserStore(DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	items, err := List(st, "")
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v, %d items", err, len(items))
	}
	id := items[0].ID

	_, err = runTodo(t, "status", id, "wontfix")
	if err == nil || !strings.Contains(err.Error(), "--reason") || !strings.Contains(err.Error(), "bashy todo status "+id+" wontfix") {
		t.Fatalf("wontfix without a reason must be refused with the command to run, got %v", err)
	}
	if _, err = runTodo(t, "status", id, "wontfix", "--reason", "   "); err == nil {
		t.Fatal("a blank reason is no reason")
	}
	if got, _ := ResolveRef(st, id); got.Status != StatusTodo {
		t.Fatalf("a refused wontfix must leave the item alone, status %q", got.Status)
	}
	if _, err = runTodo(t, "status", id, "doing", "--reason", "nope"); err == nil {
		t.Fatal("--reason belongs to wontfix only")
	}

	if out, err := runTodo(t, "status", id, "wontfix", "--reason", "deferred until the hub is live"); err != nil {
		t.Fatalf("wontfix with a reason: %v\n%s", err, out)
	}
	got, err := ResolveRef(st, id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusWontfix || got.Closed == nil {
		t.Fatalf("status %q closed %v, want wontfix + a close stamp", got.Status, got.Closed)
	}
	if !strings.Contains(got.Body, "first note") || !strings.Contains(got.Body, "Won't fix (") || !strings.Contains(got.Body, "): deferred until the hub is live") {
		t.Fatalf("the reason must be added to the notes and the notes kept, body:\n%s", got.Body)
	}

	if out, err := runTodo(t, "status", id, "todo"); err != nil {
		t.Fatalf("reopening a deferred item: %v\n%s", err, out)
	}
	if got, _ := ResolveRef(st, id); got.Status != StatusTodo || got.Closed != nil || !strings.Contains(got.Body, "deferred until the hub is live") {
		t.Fatalf("reopened item: status %q closed %v; the reason stays in the notes", got.Status, got.Closed)
	}
}
