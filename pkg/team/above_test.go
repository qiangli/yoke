package team

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
)

func TestAbove(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 1, Holder: "mgr-one", Liveness: role.LivenessLive},
			{Number: 2, Holder: "mgr-two", Liveness: role.LivenessLive},
			{Number: 3, Holder: "mgr-gone", Liveness: role.LivenessLapsed},
		}, nil
	}
	run(t, "add", "check", "--reports-to", "conductor:1", "--scope", "sprint:1")
	run(t, "assign", "check", "--to", "checker")
	run(t, "add", "late", "--reports-to", "conductor:3", "--scope", "sprint:3")
	run(t, "assign", "late", "--to", "late-one")
	for _, tc := range []struct {
		caller, target string
		want           bool
	}{
		{"mgr-one", "checker", true},
		{"checker", "mgr-one", false},  // its superior
		{"mgr-one", "mgr-two", false},  // a peer
		{"mgr-two", "checker", false},  // another chain
		{"mgr-one", "mgr-one", false},  // itself
		{"stranger", "checker", false}, // no seat
		{"mgr-gone", "late-one", false},
		{"", "checker", false},
	} {
		got, err := Above([]string{tc.caller}, []string{tc.target}, time.Now())
		if err != nil || got != tc.want {
			t.Errorf("%q above %q = %v %v, want %v", tc.caller, tc.target, got, err, tc.want)
		}
	}
	for caller, want := range map[string]string{"mgr-gone": "bashy sprint take 3 --owner mgr-gone", "mgr-one": "", "stranger": "", "": ""} {
		if _, retake := lapsedSeat([]string{caller}); retake != want {
			t.Errorf("lapsed seat of %q: %q, want %q", caller, retake, want)
		}
		if caller == "mgr-gone" && seatRank([]string{caller}) != "" {
			t.Error("a lapsed seat still ranks")
		}
	}
}
