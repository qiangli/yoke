package ask

import (
	"strings"
	"testing"
)

// Who may decide a person's approval locally, and how the decision is recorded
// (Sprint 791). An agent decides only as the person's delegate: with no
// delegation that names it and covers approvals, its allow is refused with the
// fix, nothing is recorded and the confirm token does not redeem; that includes
// an agent allowing the confirm it yielded itself. The delegate's decision is
// recorded as its own, on the person's behalf, via delegate. A person's own
// decision, with no agent identity in the process, keeps via=human.
func TestDecideAgentNeedsADelegationAndIsRecordedAsItself(t *testing.T) {
	isolateApprovals(t)
	old := detectAgentTool
	detectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { detectAgentTool = old })
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "USER", "LOGNAME"} {
		t.Setenv(k, "")
	}
	raise := func(argv ...string) Request {
		t.Helper()
		r, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: argv})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	refused := func(r Request, agent string) {
		t.Helper()
		t.Setenv("BASHY_AGENT", agent)
		_, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Token: r.Approval.Token})
		if err == nil || !strings.Contains(err.Error(), "bashy approve delegate --to "+agent) {
			t.Fatalf("%s deciding without a covering delegation: err=%v, want a refusal naming the fix", agent, err)
		}
		if _, decided := LoadDecision(r.ID); decided {
			t.Fatalf("a refused agent decision was recorded")
		}
		if d, ok := Resolve(SourceConfirm, r.Approval.Token, "", r.Approval.Argv); ok && d.Allowed() {
			t.Fatal("a refused agent decision redeemed the confirm token")
		}
	}

	// The requester is an agent acting for owner-c; it tries to allow its own confirm.
	t.Setenv("BASHY_PRINCIPAL", "owner-c")
	t.Setenv("BASHY_AGENT", "worker-x")
	own := raise("rm", "-rf", "build")
	t.Setenv("BASHY_PRINCIPAL", "")
	refused(own, "worker-x")

	t.Setenv("BASHY_AGENT", "")
	t.Setenv("BASHY_PRINCIPAL", "owner-c")
	forGenie := raise("shape", "approve", "starter", "c1")
	personal := raise("shape", "approve", "starter", "c2")

	// No delegation at all, then a delegation to someone else, then one that
	// covers only decisions: all refused.
	refused(forGenie, "genie-seat")
	t.Setenv("BASHY_AGENT", "")
	if _, err := SetDelegation(Delegation{To: "other-agent"}); err != nil {
		t.Fatal(err)
	}
	refused(forGenie, "genie-seat")
	t.Setenv("BASHY_AGENT", "")
	if _, err := SetDelegation(Delegation{To: "genie-seat", Kinds: []string{NeedDecision}}); err != nil {
		t.Fatal(err)
	}
	refused(forGenie, "genie-seat")

	// The person delegates approvals to genie-seat: its allow is accepted and
	// recorded as its own, on the person's behalf.
	t.Setenv("BASHY_AGENT", "")
	if _, err := SetDelegation(Delegation{To: "genie-seat", Kinds: []string{NeedApproval}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_AGENT", "genie-seat")
	t.Setenv("BASHY_PRINCIPAL", "")
	if _, err := Decide(forGenie.ID, Decision{Verdict: VerdictAllow, Reason: "verified"}, DecideOpts{Token: forGenie.Approval.Token}); err != nil {
		t.Fatal(err)
	}
	d, _ := LoadDecision(forGenie.ID)
	if d.By != "genie-seat" || d.OnBehalfOf != "owner-c" || d.Via != ViaDelegate {
		t.Fatalf("delegate decision recorded as by=%q onBehalfOf=%q via=%q, want genie-seat/owner-c/delegate", d.By, d.OnBehalfOf, d.Via)
	}

	// The person answers personally.
	asHuman(t)
	t.Setenv("BASHY_PRINCIPAL", "owner-c")
	if _, err := Decide(personal.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Token: personal.Approval.Token}); err != nil {
		t.Fatal(err)
	}
	if d, _ := LoadDecision(personal.ID); d.By != "owner-c" || d.Via != ViaHuman || d.OnBehalfOf != "" {
		t.Fatalf("person's decision recorded as by=%q onBehalfOf=%q via=%q", d.By, d.OnBehalfOf, d.Via)
	}
}
