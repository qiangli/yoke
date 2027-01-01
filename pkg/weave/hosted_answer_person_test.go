package weave

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/hostauth"
)

// TestTodayAnswerRecordsThePerson: a confirmation over the owner channel is
// recorded as the person's own answer on the page, with the assistant that
// proposed it beside it; looking at the request records nothing.
func TestTodayAnswerRecordsThePerson(t *testing.T) {
	isolateGateway(t)
	t.Setenv("BASHY_ASK_DIR", t.TempDir())
	t.Setenv(ask.PersonProofEnv, "none") // a service has no terminal
	for _, name := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL"} {
		t.Setenv(name, "")
	}
	human, err := hostauth.CurrentUser()
	if err != nil || human == "" {
		t.Fatalf("CurrentUser: %v", err)
	}
	t.Setenv("USER", human)
	req, err := ask.RaiseNeed(ask.NeedSpec{
		Kind: ask.NeedDecision, Title: "Did you check every item of the list?", Key: "person-record-1",
		Options: []ask.ApprovalOption{{ID: "yes", Name: "Yes"}, {ID: "no", Name: "No"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reply := executeTodayAnswer(TodayAnswerRequest{Op: "inspect", RequestID: req.ID}, human); !reply.OK {
		t.Fatalf("inspect: %+v", reply)
	}
	if d, ok := ask.LoadDecision(req.ID); ok {
		t.Fatalf("looking decided the request: %+v", d)
	}
	reply := executeTodayAnswer(TodayAnswerRequest{
		Op: "confirm", RequestID: req.ID, Verdict: ask.VerdictAllow, OptionID: "yes", ProposedBy: "Duet",
		Digest: ask.NeedDigest(req), ExpiresAt: time.Now().UTC().Add(time.Minute).Format(time.RFC3339),
	}, human)
	if !reply.OK || reply.Decision == nil {
		t.Fatalf("confirm: %+v", reply)
	}
	d := *reply.Decision
	if d.Person == nil || d.Person.Name != human || d.Person.Way != ask.PersonWayPage || d.ProposedBy != "Duet" || !ask.PersonAnswered(req, d) {
		t.Errorf("decision = %+v person = %+v, want %s's own answer on the page, proposed by Duet", d, d.Person, human)
	}
}
