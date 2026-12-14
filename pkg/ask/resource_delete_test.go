package ask

import (
	"testing"
	"time"
)

// A host-recovery fixer that wants to delete outside the pressure policy
// raises a request tagged delete: the release seat does not answer it, it
// stops at the person as go/no-go with the sizes named.
func TestResourceRecoveryDeleteStopsAtThePerson(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	asAgent(t, "fixer-agent")
	r, err := RaiseNeed(NeedSpec{
		Kind: NeedApproval, Title: "Delete old build trees to recover disk (12 GB)",
		Risk: []string{"delete"}, At: ReleaseSeat,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d, decided := LoadDecision(r.ID); decided {
		t.Fatalf("decided without the person: %+v", d)
	}
	if n := r.Approval.Need; n.CurrentLink != "owner" || n.Holder != "olivia" || !NeedsHuman(r, time.Now()) {
		t.Fatalf("not waiting on the person: %+v", n)
	}
}
