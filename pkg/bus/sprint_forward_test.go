package bus

import (
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
)

func TestMBSendSprintSeat(t *testing.T) {
	for _, tc := range []struct {
		name, to, successor, want, notice string
		live                              bool
	}{
		{"forward", "old-s851", "new-agent", "new-agent", "forwarded to new-agent: seat old-s851 retired with sprint #851", false},
		{"role", "conductor:851", "steward", "steward.test", "forwarded to steward: seat conductor:851 retired with sprint #851", false},
		{"legacy", "old-s851", "", "", "bashy ask", false},
		{"cycle", "old-s851", "second", "", "bashy ask", false},
		{"shared", "shared-agent", "new-agent", "new-agent", "forwarded to new-agent", false},
		{"shared missing", "shared-agent", "", "", "bashy mb send conductor:801", false},
		{"shared conflict", "shared-agent", "second", "", "bashy mb send conductor:802", false},
		{"shared live", "shared-agent", "second", "shared-agent", "", true},
		{"live", "old-s851", "new-agent", "old-s851", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boardInTempHome(t)
			withHostRoles(t, HostRole{Label: "steward", Topic: "steward.test"})
			old, names := role.SprintSeats, FleetNames
			t.Cleanup(func() { role.SprintSeats = old; FleetNames = names })
			FleetNames = func() []string { return []string{"old-s851", "new-agent", "second", "shared-agent"} }
			role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
				seats := []role.SprintSeat{{Number: 851, Owner: "old-s851", Ended: true, Successor: tc.successor}, {Number: 852, Owner: "second", Ended: true, Successor: "old-s851"}}
				seats = append(seats, role.SprintSeat{Number: 801, Owner: "shared-agent", Ended: true, Successor: "new-agent"}, role.SprintSeat{Number: 802, Owner: "shared-agent", Ended: true, Successor: tc.successor})
				if tc.live {
					seats = append(seats, role.SprintSeat{Number: 853, Holder: "old-s851", Owner: "shared-agent"})
				}
				return seats, nil
			}
			cmd := newMBSendCmd()
			_, receipt := attachBuffers(cmd)
			cmd.SetArgs([]string{"--as", "sender", tc.to, "regression report"})
			err := cmd.Execute()
			posts, readErr := Posts()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), tc.notice) || len(posts) != 0 {
					t.Fatalf("error=%v posts=%+v", err, posts)
				}
				return
			}
			if err != nil || len(posts) != 1 || posts[0].To != tc.want || posts[0].Body != "regression report" {
				t.Fatalf("error=%v posts=%+v", err, posts)
			}
			if !strings.Contains(receipt.String(), tc.notice) || tc.live && strings.Contains(receipt.String(), "forwarded") {
				t.Fatal(receipt.String())
			}
		})
	}
}

func TestReviewWakeDoesNotFollowRetiredConductor(t *testing.T) {
	boardInTempHome(t)
	old, names := role.SprintSeats, FleetNames
	t.Cleanup(func() { role.SprintSeats, FleetNames = old, names })
	FleetNames = func() []string { return []string{"planner", "successor"} }
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1, Owner: "planner", Ended: true, Successor: "successor"}}, nil
	}
	if err := SendReview("worker", "planner", "sprint.1", "ended"); err != nil {
		t.Fatal(err)
	}
	posts, err := Posts()
	if err != nil || len(posts) != 1 || posts[0].To != "planner" {
		t.Fatalf("review delivery: %+v, %v", posts, err)
	}
}
