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
