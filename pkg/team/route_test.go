package team

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/steward"
)

func TestTeamChainRefusesAmbiguousCaller(t *testing.T) {
	fixture(t)
	const first = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	const second = "4e4a78e0-c412-4bbb-b9fb-aeb63f6fd3f7"
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 1, Holder: "conductor-fixture", HolderInstance: first, Liveness: role.LivenessLive},
			{Number: 2, Holder: "conductor-fixture", HolderInstance: second, Liveness: role.LivenessLive},
		}, nil
	}
	t.Setenv("BASHY_AGENT", "conductor-fixture")
	t.Setenv("WEAVE_STORY", "2/fixture")
	_, err := invoke("chain")
	if err == nil || !strings.Contains(err.Error(), "conductor:1, conductor:2") ||
		!strings.Contains(err.Error(), "bashy team chain --from conductor:1") {
		t.Fatalf("ambiguous chain: %v", err)
	}
	check := func(label string, args ...string) {
		t.Helper()
		var path []Link
		if err := json.Unmarshal([]byte(run(t, append([]string{"chain", "--json"}, args...)...)), &path); err != nil {
			t.Fatal(err)
		}
		if len(path) == 0 || path[0].Label != label {
			t.Fatalf("chain starts at %+v, want %s", path, label)
		}
	}
	check("conductor:2", "--from", "conductor:2")
	t.Setenv("BASHY_INSTANCE", first)
	check("conductor:1")
}

func TestRouteRequestToSeatedSteward(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_AGENT", "vendor-harness")
	now := time.Now()
	liveness := steward.LivenessLive
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "director-agent"}, liveness, nil
	}
	scope := RequestScope{Kind: "decision", Delegate: "director-agent", Delegation: &Decisions{Kinds: []string{"decision"}}}

	r, _, err := RouteRequest("", scope, now)
	if err != nil || r.Holder != "director-agent" || r.CurrentLink != "steward" ||
		!slices.Equal(r.Hops, []Hop{{Link: "steward", At: now, Why: "landed"}}) {
		t.Fatalf("steward route: %+v (%v)", r, err)
	}
	liveness = steward.LivenessLapsed
	r, _, err = RouteRequest("", scope, now)
	if err != nil || r.CurrentLink != "owner" || !slices.Equal(r.Hops, []Hop{
		{Link: "steward", At: now, Why: "skipped-lapsed"},
		{Link: "assistant", At: now, Why: "skipped-vacant"},
		{Link: "owner", At: now, Why: "landed"},
	}) {
		t.Fatalf("lapsed steward route: %+v (%v)", r, err)
	}
}

func TestClimbSkipsLapsedConductor(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_APPROVE_HOP_NORMAL", "")
	start := time.Now()
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 1, Holder: "previous-conductor", Liveness: role.LivenessLapsed}}, nil
	}
	r := RequestRoute{
		Chain:       []string{"manager", "conductor:1", "steward", "assistant", "owner"},
		CurrentLink: "manager",
		NextClimb:   start,
	}
	scope := RequestScope{Kind: "info", Sprint: "1", Delegate: "steward-agent", Delegation: &Decisions{Kinds: []string{"info"}}}
	if moved, err := ClimbRequest(&r, scope, start.Add(-2*time.Hour), start); err != nil || !moved {
		t.Fatalf("climb: moved %v, %v", moved, err)
	}
	if r.CurrentLink != "steward" || !r.NextClimb.Equal(start.Add(2*time.Hour)) || !slices.Equal(r.Hops, []Hop{
		{Link: "conductor:1", At: start, Why: "skipped-lapsed"},
		{Link: "steward", At: start, Why: "climbed-timeout"},
	}) {
		t.Fatalf("route: %+v", r)
	}
}
