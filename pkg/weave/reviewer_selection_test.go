package weave

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/ladder"
)

func TestManagerReviewerSelection(t *testing.T) {
	scorecardEndFixture(t)
	old := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Holder: "fern"}, {Label: "steward", Holder: "reed"}, {Label: "judge", Holder: "manager-name"}}
	}
	t.Cleanup(func() { bus.HostRoles = old })
	pool := []ladder.Entrant{
		{Agent: "manager-name", Vendor: "one", Band: 4, Free: true},
		{Agent: "fern", Vendor: "two", Band: 5, Free: true},
		{Agent: "reed", Vendor: "three", Band: 5, Free: true},
		{Agent: "busy", Vendor: "two", Band: 5},
		{Agent: "low", Vendor: "two", Band: 3, Free: true},
		{Agent: "peer", Vendor: "one", Band: 5, Free: true},
		{Agent: "moss", Vendor: "two", Band: 4, Free: true},
	}
	for _, name := range []string{"", "assistant", "steward", "fern", "reed", "busy", "peer", "low", "missing", "moss"} {
		got, err := selectManagerReviewer("manager-name", name, pool)
		if err != nil || got != "moss" {
			t.Errorf("previous %q got %q, %v", name, got, err)
		}
	}
	if _, err := selectManagerReviewer("manager-name", "judge", pool); !errors.Is(err, ErrSprintReviewer) {
		t.Fatal("manager alias", err)
	}
	if _, err := selectManagerReviewer("manager-name", "assistant", pool[:6]); !errors.Is(err, ErrSprintNoReviewer) {
		t.Fatal("no replacement", err)
	}
	if _, err := selectManagerReviewer("unknown", "", pool); !errors.Is(err, ErrSprintNoReviewer) {
		t.Fatal("unknown author", err)
	}
	if strings.Contains(ErrSprintNoReviewer.Error(), "choose a personal assistant") {
		t.Fatal(ErrSprintNoReviewer)
	}
}

func TestHandoffProtectsNamedRoles(t *testing.T) {
	scorecardEndFixture(t)
	old := bus.HostRoles
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Holder: "fern"}, {Label: "steward", Holder: "reed"}}
	}
	t.Cleanup(func() { bus.HostRoles = old })
	for _, name := range []string{"assistant", "steward", "fern", "reed"} {
		if out, code := runSprint(t, "handoff", "1", "--to", name, "--reviewer", "Ada", "-m", "assignment"); code == 0 || !strings.Contains(out, "explicit request") {
			t.Fatalf("handoff to %s: %s", name, out)
		}
	}
	oldRoster := managerReviewRoster
	t.Cleanup(func() { managerReviewRoster = oldRoster })
	managerReviewRoster = func() ([]ladder.Entrant, error) {
		return []ladder.Entrant{
			{Agent: "builder", Vendor: "one", Band: 4},
			{Agent: "fern", Vendor: "two", Band: 4, Free: true},
			{Agent: "reed", Vendor: "one", Band: 4, Free: true},
		}, nil
	}
	for _, name := range []string{"assistant", "steward", "fern", "reed"} {
		want := "explicit request"
		if name == "steward" || name == "reed" {
			want = "independent reviewer"
		}
		if out, code := runSprint(t, "handoff", "1", "--to", "builder", "--reviewer", name, "-m", "assignment"); code == 0 || !strings.Contains(out, want) {
			t.Fatalf("review to %s: %s", name, out)
		}
	}
	s, err := sprintOwnerSnapshot(1)
	if err != nil || s.Lease == nil || s.Lease.Holder != "Ada" {
		t.Fatal(s, err)
	}

	m := deliveryMandate{Sprint: 1, Role: "assistant", Holder: "fern", Action: "review", Scope: "fixture review", OwnerDecision: "fixture", Issued: time.Now()}
	m.Revision, err = m.revision()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.change("issue"); err != nil {
		t.Fatal(err)
	}
	if err := checkHandoffReviewer(1, "builder", "assistant", "", true); !errors.Is(err, ErrSprintNoReviewer) {
		t.Fatal("automatic", err)
	}
	if err := checkHandoffReviewer(1, "builder", "assistant", "", false); err != nil {
		t.Fatal("named", err)
	}
	if err := checkHandoffReviewer(1, "builder", "assistant", "", false); err == nil {
		t.Fatal("reused personal request")
	}
}
