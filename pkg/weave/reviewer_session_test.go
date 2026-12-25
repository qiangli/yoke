package weave

import (
	"github.com/qiangli/yoke/pkg/bus"
	"testing"
)

func TestTodayBindReviewer(t *testing.T) {
	old := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = old })
	bus.HostRoles = func() []bus.HostRole { return []bus.HostRole{{Label: "chief", Topic: "chief.host", Holder: "judge"}} }
	s := &weaveStory{Column: "doing", Reviewer: "chief", Lease: &weaveStoryLease{Holder: "manager"}}
	weaveStoryAppend(s, "judge", kindStage, "handoff to manager: review")
	p := bus.ProvenCaller{Session: "manual", Start: "1"}
	if bindReviewer(s, p, "other") == nil {
		t.Fatal("wrong reviewer")
	}
	if err := bindReviewer(s, p, "judge"); err != nil || s.AssignedManager != "manager" {
		t.Fatal(s, err)
	}
	p.Start = "2"
	if bindReviewer(s, p, "judge") == nil {
		t.Fatal("reused session")
	}
}
