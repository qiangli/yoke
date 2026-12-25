package chat

import (
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"testing"
)

func TestTodayReviewer(t *testing.T) {
	s := role.SprintSeat{Open: true, Holder: "manager", Reviewer: "judge", ReviewerSession: "manual", ReviewerStart: "1", Assigned: "manager", Liveness: role.LivenessLive}
	caller := bus.ProvenCaller{Session: "manual", Start: "1"}
	target := room.Card{ID: "manager"}
	if !reviewerMaySteer(s, caller, target) {
		t.Fatal("handoff refused")
	}
	for _, change := range []func(*role.SprintSeat){func(s *role.SprintSeat) { s.Open = false }, func(s *role.SprintSeat) { s.Holder = "other" }, func(s *role.SprintSeat) { s.ReviewerStart = "2" }, func(s *role.SprintSeat) { s.ReviewerSession = "peer" }} {
		x := s
		change(&x)
		if reviewerMaySteer(x, caller, target) {
			t.Fatal(x)
		}
	}
}
