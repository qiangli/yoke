package ask

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
)

func mustRefuse(t *testing.T, name, id string, want error, err error) {
	t.Helper()
	if !errors.Is(err, want) || !errors.Is(err, ErrPersonNotProven) || !strings.Contains(err.Error(), "Needs you") {
		t.Errorf("%s: err = %v, want a refusal that names the page", name, err)
	}
	if id != "" {
		if d, ok := LoadDecision(id); ok {
			t.Errorf("%s: a decision was recorded: %+v", name, d)
		}
	}
}

func TestPersonAtTheCommandLineIsProven(t *testing.T) {
	isolateNeeds(t)
	need := raise(t, "--kind", "decision", "--title", "ship it", "--option", "yes", "--option", "no", "--risk", "security")
	plain := raise(t, "--", "make", "deploy")
	question := raise(t, "--kind", "decision", "--title", "decided before", "--option", "yes", "--option", "no")
	if _, _, err := runApprove(t, "allow", question, "--option", "no"); err != nil {
		t.Fatal(err)
	}
	session, err := Raise(ApprovalSpec{Source: SourceChat, Session: "card-p", Argv: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}

	// No agent variable is set in any of these: that alone proves nothing.
	t.Setenv(PersonProofEnv, "none")
	for _, verb := range []string{"allow", "deny"} {
		_, _, err := runApprove(t, verb, need)
		mustRefuse(t, verb+" a request", need, ErrNotYours, err)
		_, _, err = runApprove(t, verb, plain)
		mustRefuse(t, verb+" a command", plain, ErrNotYours, err)
	}
	_, _, err = runApprove(t, "allow", question, "--option", "yes", "--override")
	mustRefuse(t, "override", "", ErrNotYours, err)
	if d, _ := LoadDecision(question); d.OptionID != "no" {
		t.Errorf("the override replaced the answer: %+v", d)
	}
	_, err = Grant("card-p", "tester", false, nil)
	mustRefuse(t, "chat grant", session.ID, ErrNotYours, err)
	_, _, err = runApprove(t, "delegate", "--to", "some-agent")
	mustRefuse(t, "delegate", "", ErrHumanOnly, err)
	if d, ok := LoadDelegation(); ok {
		t.Errorf("a delegation was recorded: %+v", d)
	}

	// The real proof, on this process: a test run by an agent or a service is
	// refused too. At a person's own terminal there is nothing to refuse.
	t.Setenv(PersonProofEnv, "real")
	if c, err := bus.ProveCaller(); err != nil || !c.Person {
		_, _, err := runApprove(t, "allow", need, "--option", "yes")
		mustRefuse(t, "real proof", need, ErrNotYours, err)
	}

	// Proven, the same commands work.
	t.Setenv(PersonProofEnv, "")
	if _, _, err := runApprove(t, "allow", need, "--option", "yes"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runApprove(t, "allow", plain); err != nil {
		t.Fatal(err)
	}
}

func TestCheckedWaysNeedNoTerminal(t *testing.T) {
	isolateNeeds(t)
	ask := func(title string) Request {
		t.Helper()
		r, err := Find(raise(t, "--kind", "decision", "--title", title, "--option", "yes"))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	page, chat, seat, late, closed := ask("page"), ask("chat"), ask("seat"), ask("late"), ask("closed")
	if _, _, err := runApprove(t, "delegate", "--to", "deputy", "--kind", "decision"); err != nil {
		t.Fatal(err)
	}
	delegated := ask("delegated")
	seatAssistant(t, "assistant-1")
	remote, err := Raise(ApprovalSpec{Source: SourceConfirm, Argv: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	editor, reviewed, unanswered := raise(t, "--", "b"), raise(t, "--", "c"), raise(t, "--", "d")

	t.Setenv(PersonProofEnv, "none")
	allow := Decision{Verdict: VerdictAllow}
	if _, err := Decide(page.ID, Decision{Verdict: VerdictAllow, OptionID: "yes"}, DecideOpts{Via: ViaBoard, Caller: Caller{Human: page.Approval.Need.Human}}); err != nil {
		t.Errorf("page: %v", err)
	}
	if _, err := Decide(chat.ID, allow, DecideOpts{Caller: Caller{Channel: "dm"}}); err != nil {
		t.Errorf("paired chat: %v", err)
	}
	if rc, err := ApplyRemote(remoteDirective(remote), testRemotePolicy); err != nil || !rc.Applied() {
		t.Errorf("remote answer: %+v %v", rc, err)
	}
	if _, err := Decide(editor, allow, DecideOpts{Via: ViaACP, Caller: Caller{Channel: "acp"}}); err != nil {
		t.Errorf("editor: %v", err)
	}
	r, err := Find(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	if d, ok := Review(context.Background(), r, func(context.Context, Request) (string, string, error) { return VerdictAllow, "fine", nil }, time.Minute); !ok || d.By != "reviewer" {
		t.Errorf("reviewer: %+v %v", d, ok)
	}
	for _, id := range []string{unanswered, late.ID} {
		DenyUnanswered(id, "nobody answered")
		if d, ok := LoadDecision(id); !ok || d.Verdict != VerdictDeny || d.Via != ViaTimeout {
			t.Errorf("timeout: %+v %v", d, ok)
		}
	}
	asAgent(t, "assistant-1")
	if _, _, err := runApprove(t, "allow", seat.ID, "--option", "yes", "--on-instruction", "yes, do it"); err != nil {
		t.Errorf("the seat on instruction: %v", err)
	}
	if d, ok := LoadDecision(seat.ID); !ok || d.By != "assistant-1" || d.Via != ViaInstruction {
		t.Errorf("the seat's record: %+v %v", d, ok)
	}
	asAgent(t, "deputy")
	if _, _, err := runApprove(t, "deny", delegated.ID); err != nil {
		t.Errorf("delegate: %v", err)
	}
	if d, ok := LoadDecision(delegated.ID); !ok || d.By != "deputy" || d.Via != ViaDelegate {
		t.Errorf("the delegate's record: %+v %v", d, ok)
	}
	// A channel lifts the terminal proof only: an agent stays an agent.
	asAgent(t, "intruder")
	if _, err := Decide(closed.ID, allow, DecideOpts{Caller: Caller{Channel: "dm"}}); !errors.Is(err, ErrNotYours) {
		t.Errorf("an agent through a channel: %v", err)
	}
}

func TestOwnPassAnswersUnderItsOwnName(t *testing.T) {
	isolateNeeds(t)
	triage, err := RaiseNeed(NeedSpec{Kind: NeedTriage, Title: "a finding", Refs: []string{"todo:1"}})
	if err != nil {
		t.Fatal(err)
	}
	other, err := Find(raise(t, "--kind", "decision", "--title", "ship it", "--option", "yes"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(PersonProofEnv, "none")
	if err := CanDecideNeed(triage, "a-pass"); err != nil {
		t.Errorf("the pass may not answer triage: %v", err)
	}
	if err := CanDecideNeed(triage); !errors.Is(err, ErrPersonNotProven) {
		t.Errorf("a nameless caller: %v", err)
	}
	for _, duty := range []string{"a-pass", DutyTimeout} {
		if _, err := Decide(other.ID, Decision{Verdict: VerdictAllow}, DecideOpts{Caller: Caller{Duty: duty}}); !errors.Is(err, ErrNotYours) {
			t.Errorf("%s allowed a decision: %v", duty, err)
		}
	}
	if _, err := Decide(triage.ID, Decision{Verdict: VerdictAllow, Via: ViaAgent}, DecideOpts{Caller: Caller{Duty: "a-pass"}}); err != nil {
		t.Fatal(err)
	}
	if d, _ := LoadDecision(triage.ID); d.By != "a-pass" || d.OnBehalfOf != triage.Approval.Need.Human {
		t.Errorf("record = %+v, want the pass, for the person", d)
	}
}
