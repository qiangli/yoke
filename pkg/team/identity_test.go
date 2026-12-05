package team

import (
	"testing"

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
