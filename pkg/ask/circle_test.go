package ask

import "testing"

func TestCircleLeaseRule(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	if CheckCircleLease("team", "member", "worker") == nil {
		t.Fatal("missing rules allowed a lease")
	}
	writeRules(t, "", "rules:\n  - id: build\n    match: {kind: approval, labels: [pool-lease, circle:team, member:member, binding:worker]}\n    allow: approve\n")
	if err := CheckCircleLease("team", "member", "worker"); err != nil {
		t.Fatal(err)
	}
	if CheckCircleLease("team", "outside", "worker") == nil || CheckCircleLease("team", "member", "other") == nil || CheckCircleLease("guest", "member", "worker") == nil {
		t.Fatal("rule escaped its scope")
	}
}
