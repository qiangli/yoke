package ask

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/principal"
)

// The same conflicting combinations as pkg/team's TestCallerAgreesWithTheOneResolver:
// ask's caller is the one resolver's caller (Sprint 791).
func TestCallerAgentAgreesWithTheOneResolver(t *testing.T) {
	cases := []struct {
		env     map[string]string
		harness string
		agent   string
	}{
		{map[string]string{"BASHY_AGENT": "a1", "BASHY_PRINCIPAL": "dhnt:person/p"}, "", "a1"},
		{map[string]string{"BASHY_AGENT_ID": "y1", "BASHY_PRINCIPAL": "dhnt:agent/x1"}, "", "y1"},
		{map[string]string{"WEAVE_AGENT": "w1"}, "", "w1"},
		{map[string]string{"BASHY_PRINCIPAL": "dhnt:agent/x1"}, "", "x1"},
		{map[string]string{"BASHY_PRINCIPAL": "dhnt:person/p"}, "claude", "claude"},
		{map[string]string{"BASHY_PRINCIPAL": "dhnt:person/p"}, "", ""},
		{map[string]string{"BASHY_PRINCIPAL": "p2"}, "", ""},
	}
	old := detectAgentTool
	t.Cleanup(func() { detectAgentTool = old })
	for _, tc := range cases {
		for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_PRINCIPAL"} {
			t.Setenv(k, "")
		}
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		harness := tc.harness
		detectAgentTool = func() (string, bool) { return harness, harness != "" }
		if got := callerAgent(); got != tc.agent {
			t.Fatalf("%v: callerAgent = %q, want %q", tc.env, got, tc.agent)
		}
		if r := principal.ResolveCallerWith(detectAgentTool); r.IsAgent() != (tc.agent != "") {
			t.Fatalf("%v: resolver %+v disagrees with callerAgent %q", tc.env, r, tc.agent)
		}
	}
}

// K9 F1: with an agent name and an instance both set, a delegation naming
// either one is the caller's; one naming anyone else is refused.
func TestDelegationMatchesNameOrInstance(t *testing.T) {
	isolateApprovals(t)
	const id = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	for _, tc := range []struct {
		to   string
		want bool
	}{{"a1", true}, {"instance/" + id, true}, {"instance:" + strings.ToUpper(id), true}, {"other", false}} {
		t.Setenv("BASHY_AGENT", "")
		t.Setenv("BASHY_INSTANCE", "")
		t.Setenv("BASHY_PRINCIPAL", "owner-c")
		r, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"run", tc.to}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SetDelegation(Delegation{To: tc.to, Kinds: []string{NeedApproval}}); err != nil {
			t.Fatal(err)
		}
		t.Setenv("BASHY_PRINCIPAL", "")
		t.Setenv("BASHY_AGENT", "a1")
		t.Setenv("BASHY_INSTANCE", id)
		_, err = Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Token: r.Approval.Token})
		if (err == nil) != tc.want {
			t.Fatalf("delegation to %q: decide err=%v, want accepted=%v", tc.to, err, tc.want)
		}
	}
}
