package ask

import "testing"

// An agent that answers a confirm approval for an absent person is recorded
// as itself, on that person's behalf, via agent; never as the human or
// "unknown". Sprint 791 (Sprint 794's gate saw genie's allow recorded
// by=unknown via=human; present before K2, no test covered it). A person's own
// decision, with no agent identity in the process, keeps via=human.
func TestDecideAttributesAnAgentsConfirmDecision(t *testing.T) {
	isolateApprovals(t)
	old := detectAgentTool
	detectAgentTool = func() (string, bool) { return "", false }
	t.Cleanup(func() { detectAgentTool = old })
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "USER", "LOGNAME"} {
		t.Setenv(k, "")
	}
	t.Setenv("BASHY_PRINCIPAL", "owner-c")
	agentRaised, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"shape", "approve", "starter", "c1"}})
	if err != nil {
		t.Fatal(err)
	}
	personRaised, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"shape", "approve", "starter", "c2"}})
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_AGENT", "genie-seat")
	if _, err := Decide(agentRaised.ID, Decision{Verdict: VerdictAllow, Reason: "verified"}, DecideOpts{Token: agentRaised.Approval.Token}); err != nil {
		t.Fatal(err)
	}
	d, _ := LoadDecision(agentRaised.ID)
	if d.By != "genie-seat" || d.OnBehalfOf != "owner-c" || d.Via != ViaAgent {
		t.Fatalf("agent decision recorded as by=%q onBehalfOf=%q via=%q, want genie-seat/owner-c/agent", d.By, d.OnBehalfOf, d.Via)
	}

	asHuman(t) // no agent identity, no agent harness detected
	t.Setenv("BASHY_PRINCIPAL", "owner-c")
	if _, err := Decide(personRaised.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Token: personRaised.Approval.Token}); err != nil {
		t.Fatal(err)
	}
	if d, _ := LoadDecision(personRaised.ID); d.By != "owner-c" || d.Via != ViaHuman || d.OnBehalfOf != "" {
		t.Fatalf("person's decision recorded as by=%q onBehalfOf=%q via=%q", d.By, d.OnBehalfOf, d.Via)
	}
}
