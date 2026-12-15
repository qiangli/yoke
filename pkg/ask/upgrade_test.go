package ask

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
)

const upgradeDigest = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
const upgradeUndo = "bashy tool upgrade codex --undo"

// releaseSeatFixture seats a fake agent on the release seat exactly as the
// shipped template defines it (reports to the steward, host scope, decides
// upgrade, install and build).
func releaseSeatFixture(t *testing.T) {
	t.Helper()
	writeChainFixture(t, map[string]team.Role{
		ReleaseSeat: {Label: ReleaseSeat, ReportsTo: "steward", Holder: "release-agent", Scope: "host",
			Decides: &team.Decisions{Kinds: []string{NeedUpgrade, NeedInstall, NeedBuild}}},
	}, "")
}

func shortCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

func onlyUpgradeNeed(t *testing.T) Request {
	t.Helper()
	all, err := ListApprovals()
	if err != nil {
		t.Fatal(err)
	}
	var found []Request
	for _, r := range all {
		if r.IsNeed() && r.Approval.Need.Kind == NeedUpgrade {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("upgrade needs = %d, want 1", len(found))
	}
	return found[0]
}

func ownerNotes(t *testing.T, contains string) int {
	t.Helper()
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range events {
		if e.Type == room.EventNotify && e.To == "olivia" && strings.Contains(e.Body, contains) {
			count++
		}
	}
	return count
}

// assertWaitsOnOwner: the request is undecided and held by the person.
func assertWaitsOnOwner(t *testing.T, err error) Request {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "bashy approve show ") {
		t.Fatalf("an unapproved upgrade must return an error naming the fix, got %v", err)
	}
	r := onlyUpgradeNeed(t)
	if d, decided := LoadDecision(r.ID); decided {
		t.Fatalf("decided without the person: %+v", d)
	}
	if n := r.Approval.Need; n.CurrentLink != "owner" || n.Holder != "olivia" || !NeedsHuman(r, time.Now()) {
		t.Fatalf("not waiting on the person: %+v", n)
	}
	return r
}

// With the defaults the release seat approves a checksum-verified upgrade,
// nothing waits, and the person is told what changed and how to undo it.
func TestUpgradeDefaultRuleApprovedByReleaseSeat(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	asAgent(t, "fixer-agent") // the caller is not the seat holder and not the person
	// Nothing waits: the answer is there before this short deadline matters.
	if err := RequestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo); err != nil {
		t.Fatal(err)
	}
	r := onlyUpgradeNeed(t)
	d, decided := LoadDecision(r.ID)
	if !decided || !d.Allowed() || d.By != "release-agent" || d.OnBehalfOf != "olivia" ||
		d.Via != ViaAgent || d.RuleID != "default-upgrade-verified-checksum" {
		t.Fatalf("decision = %+v (decided %v)", d, decided)
	}
	if NeedsHuman(r, time.Now()) {
		t.Fatal("nothing may wait on the person under the default rule")
	}
	for _, want := range []string{"Upgrade codex from 0.171.0 to 0.177.4", upgradeDigest, "Undo: " + upgradeUndo, "allow: owner"} {
		if ownerNotes(t, want) != 1 {
			t.Fatalf("the person's note lacks %q", want)
		}
	}
}

// answerWhileWaiting starts RequestUpgrade, lets decide answer the pending
// need as someone else, and returns what the waiting caller got.
func answerWhileWaiting(t *testing.T, decide func(Request)) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- RequestUpgrade(ctx, "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo)
	}()
	var r Request
	for found := false; !found; {
		select {
		case err := <-done:
			t.Fatalf("returned before anyone answered: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		all, _ := PendingNeeds()
		for _, p := range all {
			if n := p.Approval.Need; n.Kind == NeedUpgrade && (n.CurrentLink == "owner" || n.CurrentLink == "steward") {
				r, found = p, true
			}
		}
	}
	decide(r)
	return <-done
}

// allow: owner in the host rules file turns asking back on.
func TestUpgradeAllowOwnerEscalates(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	writeRules(t, "", "rules:\n  - id: ask-me\n    match: {kind: upgrade}\n    allow: owner\n")
	asAgent(t, "fixer-agent")
	err := RequestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo)
	r := assertWaitsOnOwner(t, err)
	if ownerNotes(t, "Undo:") != 0 {
		t.Fatal("no told-and-undo note before the person answers")
	}
	// A retry joins the same pending request; the person's go is its answer.
	err = answerWhileWaiting(t, func(pending Request) {
		if pending.ID != r.ID {
			t.Errorf("a retry raised a second request: %s and %s", r.ID, pending.ID)
		}
		asHuman(t)
		if _, err := Decide(pending.ID, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
			t.Error(err)
		}
	})
	if err != nil {
		t.Fatalf("after the person allowed it: %v", err)
	}
}

// A non-delegable tag reaches the person under the default rule and under a
// host rule that would otherwise approve.
func TestUpgradeNonDelegableTagEscalatesUnderBoth(t *testing.T) {
	for name, rules := range map[string]string{
		"defaults":      "",
		"host approves": "rules:\n  - id: yes\n    match: {kind: upgrade}\n    allow: approve\n",
	} {
		t.Run(name, func(t *testing.T) {
			isolateNeeds(t)
			releaseSeatFixture(t)
			if rules != "" {
				writeRules(t, "", rules)
			}
			asAgent(t, "fixer-agent")
			err := requestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo, []string{"Delete"})
			assertWaitsOnOwner(t, err)
		})
	}
}

// No release seat: the need climbs to the steward as today, where the
// person's delegate answers it; no rule decides for a seat that is not there.
func TestUpgradeWithoutReleaseSeatGoesToSteward(t *testing.T) {
	isolateNeeds(t)
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "fixer-agent")
	err := RequestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo)
	if err == nil {
		t.Fatal("an upgrade the steward has not answered is not approved")
	}
	r := onlyUpgradeNeed(t)
	if _, decided := LoadDecision(r.ID); decided {
		t.Fatal("decided with no release seat")
	}
	if n := r.Approval.Need; n.CurrentLink != "steward" || n.Holder != "steward-agent" {
		t.Fatalf("not held by the steward: %+v", n)
	}
	err = answerWhileWaiting(t, func(pending Request) {
		asAgent(t, "steward-agent")
		if _, err := Decide(pending.ID, Decision{Verdict: VerdictDeny, Reason: "not now"}, DecideOpts{}); err != nil {
			t.Error(err)
		}
	})
	if err == nil || !strings.Contains(err.Error(), "denied by steward-agent (not now)") {
		t.Fatalf("a denied need is not approved, got %v", err)
	}
}

// The rule approves on a verified checksum only; without a digest nothing is raised.
func TestUpgradeNeedsVerifiedDigest(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	for _, digest := range []string{"", "latest", "abc123"} {
		err := RequestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", digest, upgradeUndo)
		if err == nil || !strings.Contains(err.Error(), "bashy tool upgrade codex --check") {
			t.Fatalf("digest %q: %v", digest, err)
		}
	}
	if all, _ := ListApprovals(); len(all) != 0 {
		t.Fatalf("raised %d requests without a digest", len(all))
	}
}

func TestShippedDefaultRulesParse(t *testing.T) {
	rf, err := defaultRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(rf.Rules) != 1 || rf.Rules[0].Allow != RuleApprove || rf.Rules[0].Match.Kind != NeedUpgrade ||
		len(rf.Rules[0].Match.Labels) != 1 || rf.Rules[0].Match.Labels[0] != LabelChecksumVerified {
		t.Fatalf("shipped rules = %+v", rf.Rules)
	}
}

func TestUpgradePollResumesExactDecision(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	writeRules(t, "", "rules:\n  - id: ask-me\n    match: {kind: upgrade}\n    allow: owner\n")
	asAgent(t, "fixer-agent")
	var id string
	poll := func(tag string) error {
		return PollUpgrade(t.Context(), "bashy", "v1", tag, upgradeDigest, upgradeUndo, &id)
	}
	r := assertWaitsOnOwner(t, poll("v2"))
	if id != r.ID || poll("v2") == nil {
		t.Fatal(id)
	}
	asHuman(t)
	if _, err := Decide(id, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "fixer-agent")
	if err := poll("v2"); err != nil {
		t.Fatal(err)
	}
	if poll("v3") == nil {
		t.Fatal("reused approval across releases")
	}
	onlyUpgradeNeed(t)
}
