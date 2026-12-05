package team

import (
	"testing"
	"time"
)

func TestStewardDelegationStillCoversUntaggedAndOrdinaryTaggedNeeds(t *testing.T) {
	entry := Link{Role: Role{Label: "steward", Decides: &Decisions{Kinds: []string{"info", "decision"}}}}
	for _, scope := range []RequestScope{
		{Kind: "info"},
		{Kind: "decision", Risk: []string{"review"}},
	} {
		if !entry.covers(scope, time.Now()) {
			t.Fatalf("steward delegation no longer covers %+v", scope)
		}
	}
}
