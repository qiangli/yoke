package ask

import (
	"testing"
	"time"
)

// A triage request that offers options or declares a cost asks for a choice,
// whatever its kind says: a clear-all leaves it, and a tagged one is never
// held back for its text.
func TestTriageThatAsksIsNotAReport(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "worker-1")
	options := raise(t, "--kind", "triage", "--title", "Delete the old backups?", "--option", "yes", "--option", "no")
	cost := raise(t, "--kind", "triage", "--title", "Buy the bigger plan?", "--field", "cost=200:usd")
	tagged := mustFind(t, raise(t, "--kind", "triage", "--title", "Rotate the key", "--risk", "credentials"))
	tagged.Approval.Need.Title = "bashy x: <redacted> <redacted>"
	if !NeedsHuman(tagged, time.Now()) {
		t.Fatal("a tagged request was held back for its text")
	}
	asHuman(t)
	if n, err := ClearReports(time.Now(), Caller{Human: "olivia"}); err != nil || n != 0 {
		t.Fatalf("cleared %d, %v; want none", n, err)
	}
	for _, id := range []string{options, cost} {
		if d, ok := LoadDecision(id); ok {
			t.Fatalf("%s was answered by a clear-all: %+v", id, d)
		}
	}
}
