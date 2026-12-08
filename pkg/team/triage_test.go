package team

import (
	"slices"
	"testing"
)

// Sprint 812: triage is a tag a role decides, not a new seat type. The
// documented seat is created with the ordinary add/set flags:
//
//	bashy team add admin:autofix --reports-to steward --scope host --decides triage
func TestTeamAddAutofixDecidesTriage(t *testing.T) {
	path := fixture(t)
	run(t, "add", "admin:autofix", "--reports-to", "steward", "--scope", "host", "--decides", "triage")
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := r.Roles["admin:autofix"]
	if entry.ReportsTo != "steward" || entry.Scope != "host" || entry.Decides == nil ||
		!slices.Equal(entry.Decides.Kinds, []string{"triage"}) {
		t.Fatalf("stored admin:autofix: %+v", entry)
	}
	run(t, "set", "admin:autofix", "--decides", "triage,info")
	r, err = load(path)
	if err != nil {
		t.Fatal(err)
	}
	if entry = r.Roles["admin:autofix"]; entry.Decides == nil ||
		!slices.Equal(entry.Decides.Kinds, []string{"triage", "info"}) {
		t.Fatalf("after set, admin:autofix decides: %+v", entry.Decides)
	}
}
