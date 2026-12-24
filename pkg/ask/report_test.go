package ask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

// The owner's own example: a mistyped command whose report reached the owner
// as "bashy sprint: <redacted> status <redacted>". After the command path most
// words are redaction marks, so nothing in it says what happened. Such a report
// is not put to a person; the record stays in the host intake. A report that
// says what happened is still sent.
func TestFullyRedactedReportIsNotPutToAPerson(t *testing.T) {
	for _, tc := range []struct {
		title string
		sent  bool
	}{
		{"bashy sprint: <redacted> status <redacted>", false},
		{"bashy tool: <redacted> <redacted> unknown command <redacted> <redacted>", false},
		{"<redacted>", false},
		{"bashy git: unknown flag", true},
		{"bashy go test: <path> failed", true},
		{"bashy sprint take: <redacted> not found", true},
		{"Saturday hours", true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			isolateNeeds(t)
			asAgent(t, "intake-agent")
			_, _, err := runApprove(t, "request", "--kind", "triage", "--title", tc.title)
			pending, listErr := PendingNeeds()
			if listErr != nil {
				t.Fatal(listErr)
			}
			if tc.sent {
				if err != nil || len(pending) != 1 || !NeedsHuman(pending[0], time.Now()) {
					t.Fatalf("a report that says what happened was not sent: err=%v pending=%d", err, len(pending))
				}
				return
			}
			if !errors.Is(err, ErrUnreadableReport) || len(pending) != 0 {
				t.Fatalf("a fully redacted report reached a person: err=%v pending=%d", err, len(pending))
			}
			assertNoOwnerNotice(t)
		})
	}
}

// The rule is about reports. A question is put to its person whatever its
// text reads like.
func TestFullyRedactedRuleIsForReportsOnly(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "mgr-741")
	id := raise(t, "--kind", "decision", "--title", "bashy sprint: <redacted> status <redacted>",
		"--option", "ship", "--option", "hold", "--recommend", "ship")
	if !NeedsHuman(mustFind(t, id), time.Now()) {
		t.Fatal("a decision was held back for its text")
	}
}

// A report queued before this rule, or by a path the handoff does not pass,
// is not listed for a person either: every list reads NeedsHuman.
func TestNeedsHumanLeavesOutAFullyRedactedReport(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	r := mustFind(t, raise(t, "--kind", "triage", "--title", "bashy git: unknown flag"))
	if !NeedsHuman(r, time.Now()) {
		t.Fatal("a report that says what happened is not listed")
	}
	r.Approval.Need.Title = "bashy sprint: <redacted> status <redacted>"
	if NeedsHuman(r, time.Now()) {
		t.Fatal("a fully redacted report waits on the person")
	}
}

// A report that reaches the owner by climbing the chain is refused at the same
// handoff: it never enters the owner's queue and nobody is told.
func TestFullyRedactedReportIsRefusedWhenItClimbsToTheOwner(t *testing.T) {
	isolateNeeds(t)
	t.Setenv("BASHY_APPROVE_HOP_NORMAL", "")
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := raiseNeed(NeedSpec{Kind: NeedTriage, Title: "bashy sprint: <redacted> status <redacted>", Refs: []string{"todo:fb-1"}}, start)
	if err != nil {
		t.Fatal(err)
	}
	if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "steward" {
		t.Fatalf("the report did not wait at the steward: %+v", n.RequestRoute)
	}
	climbAt(t, start.Add(2*time.Hour))
	d, ok := LoadDecision(r.ID)
	if !ok || d.Via != viaQuestionRefused || !strings.Contains(d.Reason, "fully redacted") {
		t.Fatalf("the report entered the owner's queue: decided=%v decision=%+v", ok, d)
	}
	if NeedsHuman(mustFind(t, r.ID), start.Add(2*time.Hour)) {
		t.Fatal("a fully redacted report waits on the owner after the climb")
	}
	assertNoOwnerNotice(t)
}

// The pitfall the owner named: a clear-all must never answer an approval, a
// decision or a tagged request. Nor a question: info is also how an agent
// asks the person something (the Meet director answers such a request with
// text), and only the automatic intake's notice is a report. With one real
// approval and one real question among five reports, both stay open.
func TestClearReportsAnswersReportsOnly(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	var reports []string
	for _, title := range []string{"Report one", "Report two", "Report three", "Report four", "Report five"} {
		reports = append(reports, raise(t, "--kind", "triage", "--title", title, "--ref", "todo:"+title))
	}
	notice, err := RaiseTriage(context.Background(), "fb-1", "Session server incident", "p0", "")
	if err != nil {
		t.Fatal(err)
	}
	approval := raise(t, "--kind", "approval", "--title", "Deploy the hotfix")
	decision := raise(t, "--kind", "decision", "--title", "Ship the check-in hotfix?",
		"--option", "ship:Ship now", "--option", "hold", "--recommend", "ship")
	tagged := raise(t, "--kind", "triage", "--title", "Report six", "--risk", "money")
	question := raise(t, "--kind", "info", "--title", "Which database shall I use for the import?")

	asHuman(t)
	cleared, err := ClearReports(time.Now(), Caller{Human: "olivia"})
	if err != nil || cleared != len(reports)+1 {
		t.Fatalf("cleared %d, err %v; want the five reports and the intake's notice", cleared, err)
	}
	for _, id := range append(slices.Clone(reports), notice) {
		d, ok := LoadDecision(id)
		if !ok || d.Via != ViaBoard || d.Verdict != VerdictAllow || d.OptionID != "" || !strings.Contains(d.Reason, "not an approval") || !strings.EqualFold(d.By, "olivia") {
			t.Fatalf("report %s: decided=%v decision=%+v", id, ok, d)
		}
	}
	now := time.Now()
	for _, id := range []string{approval, decision, tagged, question} {
		if _, decided := LoadDecision(id); decided {
			t.Fatalf("%s was answered by a clear-all", id)
		}
		if !NeedsHuman(mustFind(t, id), now) {
			t.Fatalf("%s no longer waits on the person", id)
		}
	}
	if cleared, err := ClearReports(now, Caller{Human: "olivia"}); err != nil || cleared != 0 {
		t.Fatalf("a second clear: %d, %v", cleared, err)
	}
}

// What counts as a report: a triage request; an info notice the automatic
// intake raised, which carries its tier; not the info request an agent raises
// to ask the person something.
func TestInfoQuestionIsNotAReport(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	notice, err := RaiseTriage(context.Background(), "fb-1", "Session server incident", "p0", "")
	if err != nil {
		t.Fatal(err)
	}
	question := raise(t, "--kind", "info", "--title", "Which database shall I use for the import?")
	if n := mustFind(t, notice).Approval.Need; n.Kind != NeedInfo || n.Tier != "p0" || !mustFind(t, notice).IsReport() {
		t.Fatalf("the intake's notice is not a report: kind=%q tier=%q", n.Kind, n.Tier)
	}
	if mustFind(t, question).IsReport() {
		t.Fatal("an agent's info question is drawn as a report")
	}
}

// assertNoOwnerNotice fails when the person was told anything about a request.
func assertNoOwnerNotice(t *testing.T) {
	t.Helper()
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == room.EventNotify && e.To == "olivia" {
			t.Fatalf("the owner was told: %q", e.Body)
		}
	}
}
