package ask

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

func TestClimbNormalThroughVacantAssistant(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_APPROVE_HOP_NORMAL", "")
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	setSprintSeats(t, role.SprintSeat{Number: 1, Holder: "conductor-agent", Liveness: role.LivenessLive})
	policy := &team.Decisions{Kinds: []string{NeedInfo}}
	writeChainFixture(t, map[string]team.Role{
		"worker":  {Label: "worker", ReportsTo: "manager", Holder: "worker-agent", Decides: policy},
		"manager": {Label: "manager", ReportsTo: "conductor:1", Holder: "manager-agent", Decides: policy},
	}, "")
	asAgent(t, "worker-agent")
	start := time.Now().Truncate(time.Second)
	r, err := raiseNeed(NeedSpec{Kind: NeedInfo, Title: "Review the plan", Sprint: "1"}, start)
	if err != nil {
		t.Fatal(err)
	}
	wantHops := []team.Hop{{Link: "manager", At: start, Why: "landed"}}
	check := func(link, holder string, deadline, now time.Time) {
		t.Helper()
		r = mustFind(t, r.ID)
		n := r.Approval.Need
		if n.CurrentLink != link || n.Holder != holder || !n.NextClimb.Equal(deadline) || !slices.EqualFunc(n.Hops, wantHops, func(a, b team.Hop) bool {
			return a.Link == b.Link && a.Why == b.Why && a.At.Equal(b.At)
		}) {
			t.Fatalf("route %+v, want %s (%s), deadline %s and hops %v", n.RequestRoute, link, holder, deadline, wantHops)
		}
		if NeedsHuman(r, now) != (link == "owner") {
			t.Fatalf("hosted approval handoff at %s", link)
		}
	}
	check("manager", "manager-agent", start.Add(2*time.Hour), start)
	for i, step := range []struct{ link, holder string }{
		{"conductor:1", "conductor-agent"},
		{"steward", "steward-agent"},
		{"owner", "olivia"},
	} {
		now := start.Add(time.Duration(i+1) * 2 * time.Hour)
		climbAt(t, now.Add(-time.Nanosecond))
		if got := mustFind(t, r.ID).Approval.Need; len(got.Hops) != len(wantHops) {
			t.Fatalf("climbed before deadline: %v", got.Hops)
		}

		// Run concurrent sweeps at the boundary to exercise the store lock.
		var sweeps sync.WaitGroup
		for range 4 {
			sweeps.Go(func() {
				if err := ClimbPending(now); err != nil {
					t.Error(err)
				}
			})
		}
		sweeps.Wait()
		next := now.Add(2 * time.Hour)
		if step.link == "owner" {
			wantHops = append(wantHops, team.Hop{Link: "assistant", At: now, Why: "skipped-vacant"})
			next = time.Time{}
		}
		wantHops = append(wantHops, team.Hop{Link: step.link, At: now, Why: "climbed-timeout"})
		check(step.link, step.holder, next, now)
		climbAt(t, now)
		check(step.link, step.holder, next, now)
	}
	climbAt(t, start.Add(24*time.Hour))
	check("owner", "olivia", time.Time{}, start.Add(24*time.Hour))
	assertOwnerClimbNotice(t, r.ID)

	directive := remoteDirective(r, func(d *RemoteDirective) { d.By = "person:olivia@fixture" })
	if receipt, err := ApplyRemote(directive, RemotePolicy{Approvers: []string{"olivia"}}); err != nil || !receipt.Applied() {
		t.Fatalf("sandbox hosted verdict: %+v, %v", receipt, err)
	}
}

func TestClimbUrgencyAndLegacyDeadline(t *testing.T) {
	for _, tc := range []struct {
		urgency string
		env     string
		value   string
		delay   time.Duration
		legacy  bool
	}{
		{urgency: "urgent", env: "BASHY_APPROVE_HOP_URGENT", delay: 15 * time.Minute},
		{urgency: "low", env: "BASHY_APPROVE_HOP_LOW", delay: 8 * time.Hour},
		{urgency: "low", env: "BASHY_APPROVE_HOP_LOW", value: "35m", delay: 35 * time.Minute, legacy: true},
	} {
		t.Run(tc.urgency+tc.value, func(t *testing.T) {
			isolateNeeds(t)
			t.Setenv(tc.env, tc.value)
			if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			r, err := raiseNeed(NeedSpec{Kind: NeedInfo, Title: "Review", Urgency: tc.urgency}, start)
			if err != nil {
				t.Fatal(err)
			}
			deadline := start.Add(tc.delay)
			n := r.Approval.Need
			if !n.NextClimb.Equal(deadline) || n.CurrentLink != "steward" {
				t.Fatalf("initial route: %+v", n.RequestRoute)
			}
			if tc.legacy {
				n.NextClimb = time.Time{}
				if err := replaceRequest(r); err != nil {
					t.Fatal(err)
				}
			}
			climbAt(t, deadline.Add(-time.Nanosecond))
			if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "steward" {
				t.Fatalf("climbed early: %+v", n.RequestRoute)
			}
			climbAt(t, deadline)
			if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "owner" {
				t.Fatalf("did not climb at deadline: %+v", n.RequestRoute)
			}
		})
	}
}

func TestClimbFromApproveAndInbox(t *testing.T) {
	for _, trigger := range []string{"approve show", "inbox"} {
		t.Run(trigger, func(t *testing.T) {
			isolateNeeds(t)
			t.Setenv("BASHY_APPROVE_HOP_URGENT", "")
			t.Setenv("BASHY_BUS_DIR", t.TempDir())
			if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
				t.Fatal(err)
			}
			r, err := raiseNeed(NeedSpec{Kind: NeedInfo, Title: "Review", Urgency: "urgent"}, time.Now().Add(-20*time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			answered, err := raiseNeed(NeedSpec{Kind: NeedInfo, Title: "Already reviewed", Urgency: "urgent"}, r.Created)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Decide(answered.ID, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
				t.Fatal(err)
			}
			if trigger == "inbox" {
				if _, err := bus.SnapshotInbox("olivia"); err != nil {
					t.Fatal(err)
				}
			} else {
				showNeed(t, r.ID)
			}
			if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "owner" {
				t.Fatalf("%s did not climb: %+v", trigger, n.RequestRoute)
			}
			if n := mustFind(t, answered.ID).Approval.Need; n.CurrentLink != "steward" || len(n.Hops) != 1 {
				t.Fatalf("%s moved an answered request: %+v", trigger, n.RequestRoute)
			}
			assertOwnerClimbNotice(t, r.ID)
		})
	}
}

func TestClimbRetriesOwnerNotice(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_APPROVE_HOP_NORMAL", "")
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := raiseNeed(NeedSpec{Kind: NeedInfo, Title: "Review"}, start)
	if err != nil {
		t.Fatal(err)
	}
	roomDir := os.Getenv("BASHY_ROOM_DIR")
	badRoom := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badRoom, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_ROOM_DIR", badRoom)
	deadline := start.Add(2 * time.Hour)
	if err := ClimbPending(deadline); err == nil {
		t.Fatal("expected a notification write failure")
	}
	if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "owner" || !n.OwnerNoticePending {
		t.Fatalf("route was not saved for retry: %+v", n)
	}
	t.Setenv("BASHY_ROOM_DIR", roomDir)
	climbAt(t, deadline)
	climbAt(t, deadline)
	assertOwnerClimbNotice(t, r.ID)
}

func climbAt(t *testing.T, now time.Time) {
	t.Helper()
	if err := ClimbPending(now); err != nil {
		t.Fatal(err)
	}
}

func assertOwnerClimbNotice(t *testing.T, id string) {
	t.Helper()
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range events {
		if e.Type == room.EventNotify && e.To == "olivia" && strings.Contains(e.Body, "bashy approve show "+id) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("owner notification count = %d, want 1", count)
	}
}
