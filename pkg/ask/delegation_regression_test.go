package ask

import "testing"

func TestOrdinaryDelegationStillCoversUntaggedAndOrdinaryTaggedNeeds(t *testing.T) {
	d := Delegation{Kinds: []string{NeedInfo, NeedDecision}}
	for _, need := range []*Need{
		{Kind: NeedInfo},
		{Kind: NeedDecision, Risk: []string{"review"}},
	} {
		if !d.covers(need, "794") {
			t.Fatalf("ordinary delegation no longer covers %+v", need)
		}
	}
}
