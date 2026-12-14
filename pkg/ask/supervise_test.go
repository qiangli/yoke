package ask

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSupervisionPolicy(t *testing.T) {
	isolateApprovals(t)
	t.Setenv("USER", "owner")
	const item = "sprint:example"
	check := func(id string, want bool) {
		t.Helper()
		policy, err := SupervisionPolicy()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := policy(id); err != nil || got != want {
			t.Fatalf("%s allowed=%v want %v: %v", id, got, want, err)
		}
	}
	check(item, false)
	r, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Key: "supervise:" + item, Title: "Supervise " + item + "?"})
	if err != nil {
		t.Fatal(err)
	}
	check(item, false)
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Caller: Caller{Human: "owner"}}); err != nil {
		t.Fatal(err)
	}
	check(item, true)
	check("sprint:other", false)
	path := rulesCandidates("")[0]
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("rules:\n  - id: auto\n    match: {kind: approval, labels: [supervise, todo]}\n    allow: approve\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check("todo:test", true)
	pending, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Key: "supervise:todo:test", Title: "Supervise todo:test?"})
	if err != nil {
		t.Fatal(err)
	}
	check("todo:test", false)
	if _, err = Decide(pending.ID, Decision{Verdict: VerdictDeny}, DecideOpts{Caller: Caller{Human: "owner"}}); err != nil {
		t.Fatal(err)
	}
	check("todo:test", false)
	check("sprint:other", false)
}
