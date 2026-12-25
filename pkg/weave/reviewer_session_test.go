package weave

import (
	"github.com/qiangli/yoke/pkg/bus"
	"strings"
	"testing"
)

func TestTodayBindReviewer(t *testing.T) {
	old := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = old })
	bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "chief", Topic: "chief.host", Holder: "judge"}} }
	s := &weaveStory{Column: "doing", Reviewer: "chief", Lease: &weaveStoryLease{Holder: "manager"}}
	weaveStoryAppend(s, "judge", kindStage, "handoff to manager: review")
	p := bus.ProvenCaller{Session: "manual", Start: "1"}
	if err := bindReviewer(s, p, "other"); err == nil || !strings.Contains(err.Error(), "hands the sprint back") || !strings.Contains(err.Error(), "takes it") || !strings.Contains(err.Error(), "hands it over again") || s.ReviewerSession != "" {
		t.Fatalf("wrong reviewer must be refused with recovery steps: %v", err)
	}
	if err := bindReviewer(s, p, "judge"); err != nil || s.AssignedManager != "manager" {
		t.Fatal(s, err)
	}
	p.Start = "2"
	if bindReviewer(s, p, "judge") == nil {
		t.Fatal("reused session")
	}
}
