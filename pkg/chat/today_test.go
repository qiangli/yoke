package chat

import (
	"errors"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"testing"
	"time"
)

func TestTodayReviewer(t *testing.T) {
	s := role.SprintSeat{Open: true, Holder: "manager", Reviewer: "judge", ReviewerSession: "manual", ReviewerStart: "1", Assigned: "manager", Liveness: role.LivenessLive}
	caller := bus.ProvenCaller{Session: "manual", Start: "1"}
	target := room.Card{ID: "manager"}
	old, above, lease := role.SprintSeats, seatAbove, leaseHolder
	t.Cleanup(func() { role.SprintSeats, seatAbove, leaseHolder = old, above, lease })
	seatAbove = func([]string, []string) (bool, error) { return false, nil }
	leaseHolder = func(string, string, string) bool { return false }
	current := s
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return []role.SprintSeat{current}, nil }
	if why, err := maySteer(caller, target); err != nil || why != "handoff reviewer" {
		t.Fatal(why, err)
	}
	for _, change := range []func(*role.SprintSeat){
		func(x *role.SprintSeat) { x.Open = false },
		func(x *role.SprintSeat) { x.Holder = "other" },
		func(x *role.SprintSeat) { x.Assigned = "other" },
		func(x *role.SprintSeat) { x.HolderInstance = "other" },
		func(x *role.SprintSeat) { x.ReviewerStart = "2" },
		func(x *role.SprintSeat) { x.ReviewerSession = "peer" },
	} {
		current = s
		change(&current)
		if _, err := maySteer(caller, target); err == nil {
			t.Fatal(current)
		}
	}
	failure := errors.New("board unavailable")
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return nil, failure }
	if _, err := maySteer(caller, target); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}
