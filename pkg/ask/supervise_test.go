package ask

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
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
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Via: ViaBoard, Caller: Caller{Human: "owner"}}); err != nil {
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
	if _, err = Decide(pending.ID, Decision{Verdict: VerdictDeny}, DecideOpts{Via: ViaBoard, Caller: Caller{Human: "owner"}}); err != nil {
		t.Fatal(err)
	}
	check("todo:test", false)
	check("sprint:other", false)
}

// TestSupervisionTakesPageAndTerminalOnly: an item is supervised on the owner's
// own yes given on the page or at the terminal. A yes on another way stays
// recorded and does not start supervision.
func TestSupervisionTakesPageAndTerminalOnly(t *testing.T) {
	isolateApprovals(t)
	t.Setenv("USER", "owner")
	for _, c := range []struct {
		item string
		opt  DecideOpts
		way  string
		want bool
	}{
		{"sprint:page", DecideOpts{Via: ViaBoard, Caller: Caller{Human: "owner"}}, PersonWayPage, true},
		{"sprint:terminal", DecideOpts{}, PersonWayTerminal, true},
		{"sprint:remote", DecideOpts{Via: ViaRemote, Caller: Caller{Human: "owner"}}, PersonWayRemote, false},
		{"sprint:chat", DecideOpts{Caller: Caller{Channel: "dm"}}, PersonWayChat, false},
		{"sprint:other", DecideOpts{Via: "somewhere", Caller: Caller{Human: "owner"}}, "", false},
	} {
		r, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Key: "supervise:" + c.item, Title: "Supervise " + c.item + "?"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, c.opt); err != nil {
			t.Fatalf("%s: %v", c.item, err)
		}
		d, ok := LoadDecision(r.ID)
		if way := ""; !ok || !d.Allowed() || d.By != "owner" || func() bool {
			if d.Person != nil {
				way = d.Person.Way
			}
			return way != c.way
		}() {
			t.Fatalf("%s: recorded %+v (person %+v), want the owner's yes on way %q", c.item, d, d.Person, c.way)
		}
		policy, err := SupervisionPolicy()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := policy(c.item); err != nil || got != c.want {
			t.Errorf("%s: supervised=%v want %v: %v", c.item, got, c.want, err)
		}
	}
}

func TestSupervisionFixPolicy(t *testing.T) {
	isolateApprovals(t)
	t.Setenv("USER", "owner")
	check := func(want bool) {
		t.Helper()
		gate, err := SupervisionGate()
		if err != nil {
			t.Fatal(err)
		}
		for _, fix := range []bool{false, true, false} {
			if got, err := gate("todo:test", fix); err != nil || got != (fix && want) {
				t.Fatalf("fix=%v allowed=%v err=%v", fix, got, err)
			}
		}
	}
	check(true)
	path := rulesCandidates("")[0]
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("supervise: {priority: p2, max_depth: 0, root_sprints: 5, failures: 2}\nrules:\n  - id: hold\n    match: {kind: approval, labels: [supervise, todo]}\n    allow: owner\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rules, _, err := LoadRules("")
	if err != nil || !reflect.DeepEqual(rules.Supervise, SupervisionLimits{Kinds: []string{"bug"}, SupervisorBand: 5, Priority: "p2", MaxDepth: 0, RootSprints: 5, Failures: 2, StallFresh: 10 * time.Minute, StallClaimed: 30 * time.Minute, WaterMarkDays: 10, MarksWindow: 7 * 24 * time.Hour}) {
		t.Fatal(rules, err)
	}
	check(false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := RaiseNeed(NeedSpec{Kind: NeedApproval, Key: "supervise:todo:test", Title: "Supervise todo:test?"}); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestStallThresholdsPrecedence(t *testing.T) {
	isolateApprovals(t)
	t.Setenv("BASHY_STALL_FRESH", "")
	t.Setenv("BASHY_STALL_CLAIMED", "")
	check := func(f, c, wf, wc time.Duration) {
		t.Helper()
		a, b := StallThresholds(f, c)
		if a != wf || b != wc {
			t.Fatalf("got %v/%v, want %v/%v", a, b, wf, wc)
		}
	}
	check(0, 0, 10*time.Minute, 30*time.Minute)
	path := rulesCandidates("")[0]
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("supervise: {stall_fresh: 1m, stall_claimed: 2m}"), 0600); err != nil {
		t.Fatal(err)
	}
	check(0, 0, time.Minute, 2*time.Minute)
	t.Setenv("BASHY_STALL_FRESH", "3s")
	check(0, 0, 3*time.Second, 2*time.Minute)
	t.Setenv("BASHY_STALL_CLAIMED", "4s")
	check(0, 0, 3*time.Second, 4*time.Second)
	check(time.Second, time.Hour, time.Second, time.Hour)
}
