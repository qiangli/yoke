package ask

import (
	"errors"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

// A command the outpost's gateway runs for the signed-in owner through a
// remote assistant (card 840f8f3eab1c). The record carries the owner's name;
// that name is no right. Every person-only check refuses the gateway channel
// as it refuses any agent, with or without the person's words.

func asGatewayCommand(t *testing.T) {
	t.Helper()
	asHuman(t)
	bus.SetGatewayRecord("owner@example.test", "Duet")
	t.Cleanup(func() { bus.SetGatewayRecord("", "") })
	t.Setenv("BASHY_GATEWAY_CAP", "read,write")
	t.Setenv("BASHY_GATEWAY_CALLER", "owner@example.test")
}

func TestGatewayCallerFailsPersonOnlyChecks(t *testing.T) {
	isolateNeeds(t)
	approval := raise(t, "--kind", "approval", "--title", "Merge it?")
	need := raise(t, "--kind", "decision", "--title", "Ship it?")
	asGatewayCommand(t)
	checks := []struct {
		name string
		run  func() error
		want error
	}{
		{"approve allow", func() error { _, _, err := runApprove(t, "allow", approval); return err }, ErrNotYours},
		{"approve allow on a need", func() error { _, _, err := runApprove(t, "allow", need); return err }, ErrNotYours},
		{"approve allow on the person's words", func() error { _, _, err := runApprove(t, "allow", need, "--on-instruction", ownerWords); return err }, ErrNotYours},
		{"approve deny on the person's words", func() error { _, _, err := runApprove(t, "deny", need, "--on-instruction", ownerWords); return err }, ErrNotYours},
		{"override", func() error { _, _, err := runApprove(t, "allow", need, "--override"); return err }, ErrOverrideHumanOnly},
		{"revoke", func() error { _, _, err := runApprove(t, "delegate", "--revoke"); return err }, ErrHumanOnly},
		{"delegation", func() error {
			_, _, err := runApprove(t, "delegate", "--to", "steward-agent", "--kind", "approval")
			return err
		}, ErrHumanOnly},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.run(); !errors.Is(err, check.want) {
				t.Fatalf("%s: %v, want %v", check.name, err, check.want)
			}
			for _, r := range []string{approval, need} {
				if _, ok := LoadDecision(mustFind(t, r).ID); ok {
					t.Fatal("a decision was recorded")
				}
			}
		})
	}
	if d, ok := LoadDelegation(); ok {
		t.Fatalf("a delegation was written: %+v", d)
	}
}

// The approval that releases a gated gateway run is the person's: the
// assistant whose call is waiting cannot release it, on words or not.
func TestGatewayCallerCannotReleaseAGatedRun(t *testing.T) {
	isolateNeeds(t)
	argv := []string{"sprint", "start", "5", "--instruction", "go"}
	r, err := Raise(ApprovalSpec{Source: SourceGateway, Argv: argv, Effects: []string{"spend"}, Session: "task-1", Token: GatewayDigest(argv, "host", "task-1"), Prompt: "gateway run sprint start"})
	if err != nil {
		t.Fatal(err)
	}
	asGatewayCommand(t)
	for _, args := range [][]string{{"allow", r.ID}, {"allow", r.ID, "--on-instruction", ownerWords}, {"deny", r.ID}} {
		if _, _, err := runApprove(t, args...); err == nil || !strings.Contains(err.Error(), "a person answers it") {
			t.Fatalf("%v: the gateway released its own run: %v", args, err)
		}
	}
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{}); err == nil {
		t.Fatal("Decide released the run")
	}
	if _, ok := LoadDecision(mustFind(t, r.ID).ID); ok {
		t.Fatal("the gated run was released")
	}
	// The person at a plain terminal releases it as before.
	bus.SetGatewayRecord("", "")
	t.Setenv("BASHY_GATEWAY_CAP", "")
	asHuman(t)
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{}); err != nil {
		t.Fatalf("the person could not release it: %v", err)
	}
}

func TestGatewayCannotDelegateOnInstruction(t *testing.T) {
	isolateNeeds(t)
	asGatewayCommand(t)
	if _, err := SetDelegation(Delegation{To: "steward-agent", Kinds: []string{"approval"}, Instruction: ownerWords}); !errors.Is(err, ErrHumanOnly) {
		t.Fatal(err)
	}
}

func TestGatewayCannotApproveOwnerRelease(t *testing.T) {
	isolateNeeds(t)
	releaseSeatFixture(t)
	writeRules(t, "", "rules:\n  - id: ask-me\n    match: {kind: upgrade}\n    allow: owner\n")
	asAgent(t, "fixer-agent")
	r := assertWaitsOnOwner(t, RequestUpgrade(shortCtx(t), "codex", "0.171.0", "0.177.4", upgradeDigest, upgradeUndo))
	asGatewayCommand(t)
	if _, err := Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Instruction: ownerWords}); !errors.Is(err, ErrNotYours) {
		t.Fatal(err)
	}
	if _, ok := LoadDecision(r.ID); ok {
		t.Fatal("release was approved")
	}
}

func TestGatewayLaunchedDelegateStillRefused(t *testing.T) {
	isolateNeeds(t)
	asHuman(t)
	if _, err := SetDelegation(Delegation{To: "steward-agent", Kinds: []string{"approval"}}); err != nil {
		t.Fatal(err)
	}
	id := raise(t, "--kind", "approval", "--title", "Low-risk check")
	asAgent(t, "steward-agent")
	t.Setenv("BASHY_GATEWAY_CAP", "exec,net,spend,write")
	if _, err := Decide(id, Decision{Verdict: VerdictAllow}, DecideOpts{}); !errors.Is(err, ErrNotYours) {
		t.Fatalf("gateway-capped delegate decided: %v", err)
	}
	if _, ok := LoadDecision(mustFind(t, id).ID); ok {
		t.Fatal("decision recorded under gateway cap")
	}
}
