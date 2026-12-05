package team

import (
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/steward"

	"github.com/qiangli/yoke/pkg/principal"
	"github.com/qiangli/yoke/pkg/role"
)

// identityCases are conflicting combinations of the identity variables; the
// same table is asserted in pkg/ask, so the chain and the approvals queue
// resolve every one of them to the same caller (Sprint 791).
var identityCases = []struct {
	name    string
	env     map[string]string
	harness string
	agent   bool
	who     string
}{
	{"agent beats person principal", map[string]string{"BASHY_AGENT": "a1", "BASHY_PRINCIPAL": "dhnt:person/p"}, "", true, "a1"},
	{"agent id beats agent urn", map[string]string{"BASHY_AGENT_ID": "y1", "BASHY_PRINCIPAL": "dhnt:agent/x1"}, "", true, "y1"},
	{"weave agent alone", map[string]string{"WEAVE_AGENT": "w1"}, "", true, "w1"},
	{"agent urn alone", map[string]string{"BASHY_PRINCIPAL": "dhnt:agent/x1"}, "", true, "x1"},
	{"harness beats person principal", map[string]string{"BASHY_PRINCIPAL": "dhnt:person/p"}, "claude", true, "claude"},
	{"person urn alone", map[string]string{"BASHY_PRINCIPAL": "dhnt:person/p"}, "", false, "p"},
	{"bare principal alone", map[string]string{"BASHY_PRINCIPAL": "p2"}, "", false, "p2"},
}

func clearIdentity(t *testing.T) {
	t.Helper()
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL", "USER", "LOGNAME"} {
		t.Setenv(k, "")
	}
}

func TestCallerAgreesWithTheOneResolver(t *testing.T) {
	old := principal.DetectAgentTool
	t.Cleanup(func() { principal.DetectAgentTool = old })
	for _, tc := range identityCases {
		t.Run(tc.name, func(t *testing.T) {
			clearIdentity(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			principal.DetectAgentTool = func() (string, bool) { return tc.harness, tc.harness != "" }
			actor, err := currentCaller(false)
			if err != nil {
				t.Fatal(err)
			}
			if actor.person == tc.agent || actor.name != tc.who {
				t.Fatalf("team caller = %+v, want agent=%v %q", actor, tc.agent, tc.who)
			}
			if r := principal.ResolveCaller(); r.IsAgent() != tc.agent {
				t.Fatalf("resolver = %+v disagrees", r)
			}
		})
	}
}

// A link held by an agent is satisfied only by that agent: a person-kind
// principal carrying the steward holder's name is not the steward, and an
// agent carrying the owner's name is not the owner. Both ways round.
func TestHolderMatchComparesActorKind(t *testing.T) {
	steward := Link{Role: Role{Label: "steward", Holder: "genie-steward"}, Liveness: role.LivenessLive}
	owner := Link{Role: Role{Label: "owner", Holder: "owner-c"}, Liveness: role.LivenessUnknown}
	for _, c := range []struct {
		link  Link
		actor caller
		want  bool
	}{
		{steward, caller{name: "genie-steward"}, true},
		{steward, caller{name: "genie-steward", person: true}, false},
		{owner, caller{name: "owner-c", person: true}, true},
		{owner, caller{name: "owner-c"}, false},
	} {
		if got := c.link.heldBy(c.actor); got != c.want {
			t.Errorf("%s heldBy %+v = %v, want %v", c.link.Label, c.actor, got, c.want)
		}
		if got := c.link.matchesCaller(c.actor); got != c.want {
			t.Errorf("%s matchesCaller %+v = %v, want %v", c.link.Label, c.actor, got, c.want)
		}
	}
}

// F5a: a person's delegation to agent-b applies to the steward link only while
// agent-b holds it. With agent-a seated, the request must not land on agent-a
// (wrongly accepted); with agent-b seated, it lands on agent-b (not wrongly
// refused).
func TestDelegationBindsToTheNamedAgent(t *testing.T) {
	fixture(t)
	t.Setenv("BASHY_AGENT", "vendor-harness")
	now := time.Now()
	holder := "agent-a"
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: holder}, steward.LivenessLive, nil
	}
	scope := RequestScope{Kind: "decision", Delegate: "agent-b", Delegation: &Decisions{Kinds: []string{"decision"}, Delegate: "agent-b"}}
	r, _, err := RouteRequest("", scope, now)
	if err != nil || r.CurrentLink == "steward" || r.Holder == "agent-a" {
		t.Fatalf("agent-a decided under agent-b's delegation: %+v (%v)", r, err)
	}
	holder = "agent-b"
	r, _, err = RouteRequest("", scope, now)
	if err != nil || r.CurrentLink != "steward" || r.Holder != "agent-b" {
		t.Fatalf("the named delegate was refused: %+v (%v)", r, err)
	}
}

// F5b: a caller whose name matches an instance-held seat but who carries no
// instance is not that holder; routing refuses with the fix instead of
// treating it as the seat and skipping it.
func TestInstanceHeldSeatIsNotMatchedByName(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 7, Holder: "claude", HolderInstance: "1b48ac73-a409-4eea-8251-b250bb6472ad", Liveness: role.LivenessLive}}, nil
	}
	t.Setenv("BASHY_AGENT", "claude")
	_, _, err := RouteRequest("", RequestScope{Kind: "decision", Sprint: "7"}, time.Now())
	if err == nil || !strings.Contains(err.Error(), "--from conductor:7") {
		t.Fatalf("a same-name caller without the instance was not refused: %v", err)
	}
}

// F3: the write path authenticates as the same caller the read path resolves.
func TestWritePathUsesTheOneResolver(t *testing.T) {
	old := principal.DetectAgentTool
	t.Cleanup(func() { principal.DetectAgentTool = old })
	principal.DetectAgentTool = func() (string, bool) { return "", false }
	for _, tc := range identityCases {
		if !tc.agent || tc.harness != "" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			clearIdentity(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			actor, err := currentCaller(true)
			if err == nil && actor.name != tc.who {
				t.Fatalf("write path wrote as %q, want %q", actor.name, tc.who)
			}
			if err != nil && !strings.Contains(err.Error(), `"`+tc.who+`"`) {
				t.Fatalf("write path authenticated as someone other than %q: %v", tc.who, err)
			}
		})
	}
}
