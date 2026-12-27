package room

import "testing"

// Every combination of what can and cannot be read: a known difference frees
// the card, one agreement holds it, two prove it, and nothing known frees it.
func TestHolderFacts(t *testing.T) {
	for _, owner := range []string{"mine", "other", "unknown"} {
		for _, start := range []string{"same", "differs", "unreadable", "empty", "not recorded"} {
			is := holderFacts{mine: owner == "mine", ownerKnown: owner != "unknown", start: "t1", startKnown: true}
			recorded := "t1"
			switch start {
			case "differs":
				recorded = "t0"
			case "unreadable":
				is.start, is.startKnown = "", false
			case "empty":
				is.start = ""
			case "not recorded":
				recorded = ""
			}
			wantHeld := owner != "other" && start != "differs" && (owner == "mine" || start == "same")
			wantProven := owner == "mine" && start == "same"
			if held, proven := is.judge(recorded); held != wantHeld || proven != wantProven {
				t.Errorf("owner %s, start %s: held %v proven %v", owner, start, held, proven)
			}
		}
	}
}
