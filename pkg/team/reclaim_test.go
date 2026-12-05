package team

import (
	"slices"
	"testing"
)

func TestReclaimScopedRolesRemovesSprintKeepsHost(t *testing.T) {
	path := fixture(t)
	run(t, "add", "architect:791", "--reports-to", "steward", "--scope", "sprint:791")
	run(t, "add", "reviewer:791", "--reports-to", "architect:791", "--scope", "host")
	run(t, "add", "host-role", "--reports-to", "steward")

	removed, err := RemoveScopedRoles("sprint:791")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"architect:791"}) {
		t.Fatalf("removed = %v, want [architect:791]", removed)
	}
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := r.Roles["architect:791"]; ok {
		t.Fatal("sprint-scoped role still present")
	}
	child, ok := r.Roles["reviewer:791"]
	if !ok {
		t.Fatal("child role was removed with its parent")
	}
	if child.ReportsTo != "steward" {
		t.Fatalf("child re-parented to %q, want steward", child.ReportsTo)
	}
	if _, ok := r.Roles["host-role"]; !ok {
		t.Fatal("host role was removed")
	}
	// Idempotent: a second reclaim removes nothing.
	removed, err = RemoveScopedRoles("sprint:791")
	if err != nil || len(removed) != 0 {
		t.Fatalf("second reclaim = %v, %v", removed, err)
	}
}

func TestReclaimScopedRolesRemovesTaskScope(t *testing.T) {
	path := fixture(t)
	run(t, "add", "task-role", "--reports-to", "steward", "--scope", "task:abc12345")
	run(t, "add", "host-role", "--reports-to", "steward")
	removed, err := RemoveScopedRoles("task:abc12345")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(removed, []string{"task-role"}) {
		t.Fatalf("removed = %v", removed)
	}
	r, _ := load(path)
	if _, ok := r.Roles["task-role"]; ok {
		t.Fatal("task-scoped role still present")
	}
	if _, ok := r.Roles["host-role"]; !ok {
		t.Fatal("host role was removed")
	}
	if _, err := RemoveScopedRoles("host"); err == nil {
		t.Fatal("host scope must not be reclaimable")
	}
}
