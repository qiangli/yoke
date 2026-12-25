package ask

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/room"
)

// A report needs no decision, so it is never put to a person: it is raised
// silently and found in the feedback list, whatever its text reads like (todo
// 8b2f9be8755f). The owner's own example was a mistyped command reaching them
// as "bashy sprint: <redacted> status <redacted>"; a readable one did too. A
// report that carries a risk tag — a policy, credential or budget matter — is
// a real question and still reaches the owner.
func TestReportIsSilentNotPutToAPerson(t *testing.T) {
	for _, tc := range []struct {
		title string
		risk  string
		seen  bool // reaches the person
	}{
		{"bashy sprint: <redacted> status <redacted>", "", false},
		{"bashy git: unknown flag", "", false},
		{"bashy go test: <path> failed", "", false},
		{"Saturday hours", "", false},
		{"Rotate the signing key", "credentials", true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			isolateNeeds(t)
			asAgent(t, "intake-agent")
			args := []string{"--kind", "triage", "--title", tc.title, "--ref", "todo:fb-1"}
			if tc.risk != "" {
				args = append(args, "--risk", tc.risk)
			}
			r := mustFind(t, raise(t, args...))
			if got := NeedsHuman(r, time.Now()); got != tc.seen {
				t.Fatalf("NeedsHuman=%v, want %v", got, tc.seen)
			}
			if !tc.seen {
				assertNoOwnerNotice(t)
			}
		})
	}
}

// The steward or delegate used to get "Approval waiting" for every report
// (about ten a day); now no one is messaged. A real decision to the same seat
// is still delivered.
func TestReportDoesNotNotifyAnyone(t *testing.T) {
	isolateNeeds(t)
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	got := stubNotify(t, nil)
	asAgent(t, "intake-agent")
	raise(t, "--kind", "triage", "--title", "bashy git: unknown flag", "--ref", "todo:fb-1")
	if len(*got) != 0 {
		t.Fatalf("a report was announced to someone: %v", *got)
	}
	raise(t, "--kind", "decision", "--title", "Ship it?", "--option", "yes", "--option", "no")
	if len(*got) == 0 {
		t.Fatal("a real decision was not announced to the chain")
	}
}

// A report never climbs the chain to the owner: with the steward seat empty it
// stays a silent item, not decided and waiting on no one.
func TestReportDoesNotClimbToOwner(t *testing.T) {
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
	climbAt(t, start.Add(2*time.Hour))
	if _, decided := LoadDecision(r.ID); decided {
		t.Fatal("a report was decided by a climb")
	}
	if NeedsHuman(mustFind(t, r.ID), start.Add(2*time.Hour)) {
		t.Fatal("a report waits on the owner after a climb")
	}
	assertNoOwnerNotice(t)
}

// A report reaps itself after ReportTTL so the queue does not fill; a real
// question keeps the longer NeedTTL.
func TestReportUsesShortTTL(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	report := mustFind(t, raise(t, "--kind", "triage", "--title", "bashy git: unknown flag", "--ref", "todo:fb-1"))
	question := mustFind(t, raise(t, "--kind", "decision", "--title", "Ship?", "--option", "a", "--option", "b"))
	if d := report.Expires.Sub(report.Created); d > ReportTTL+time.Minute || d < ReportTTL-time.Minute {
		t.Fatalf("report TTL = %s, want ~%s", d, ReportTTL)
	}
	if d := question.Expires.Sub(question.Created); d < NeedTTL-time.Minute {
		t.Fatalf("question TTL = %s, want ~%s", d, NeedTTL)
	}
}

// A real question still reaches the owner, whatever changed for reports: a
// decision, an approval, an info an agent asks the person, and a risk-tagged
// report (a budget matter). "When unsure, it reaches the owner."
func TestRealQuestionReachesOwner(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"decision", []string{"--kind", "decision", "--title", "Ship?", "--option", "ship", "--option", "hold"}},
		{"approval", []string{"--kind", "approval", "--title", "Deploy the hotfix"}},
		{"info-question", []string{"--kind", "info", "--title", "Which database for the import?"}},
		{"tagged-report", []string{"--kind", "triage", "--title", "Rotate the key", "--risk", "money"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNeeds(t)
			asAgent(t, "mgr-741")
			if !NeedsHuman(mustFind(t, raise(t, tc.args...)), now) {
				t.Fatalf("%s did not reach the owner", tc.name)
			}
		})
	}
}

// The rule is about reports. A question is put to its person whatever its text
// reads like: a decision with redacted-looking text still waits on the person.
func TestReportRuleIsForReportsOnly(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "mgr-741")
	id := raise(t, "--kind", "decision", "--title", "bashy sprint: <redacted> status <redacted>",
		"--option", "ship", "--option", "hold", "--recommend", "ship")
	if !NeedsHuman(mustFind(t, id), time.Now()) {
		t.Fatal("a decision was held back for its text")
	}
}

// Every list reads NeedsHuman, so a report — readable or not — is left out of
// what waits on a person; a risk-tagged report is kept.
func TestNeedsHumanLeavesOutAReport(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	if NeedsHuman(mustFind(t, raise(t, "--kind", "triage", "--title", "bashy git: unknown flag", "--ref", "todo:fb-1")), time.Now()) {
		t.Fatal("a report waits on the person")
	}
	if !NeedsHuman(mustFind(t, raise(t, "--kind", "triage", "--title", "Rotate the key", "--risk", "credentials")), time.Now()) {
		t.Fatal("a risk-tagged report is not listed")
	}
}

// Reports are silent: they never wait on a person, so a clear-all finds
// nothing to clear, while the real approval, decision, tagged report and
// question all keep waiting.
func TestClearReportsClearsNothingReportsAreSilent(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	for _, title := range []string{"Report one", "Report two", "Report three"} {
		raise(t, "--kind", "triage", "--title", title, "--ref", "todo:"+title)
	}
	if _, err := RaiseTriage(context.Background(), "fb-1", "Session server incident", "p0", ""); err != nil {
		t.Fatal(err)
	}
	approval := raise(t, "--kind", "approval", "--title", "Deploy the hotfix")
	decision := raise(t, "--kind", "decision", "--title", "Ship?", "--option", "ship:Ship now", "--option", "hold", "--recommend", "ship")
	tagged := raise(t, "--kind", "triage", "--title", "Report six", "--risk", "money")
	question := raise(t, "--kind", "info", "--title", "Which database for the import?")

	asHuman(t)
	cleared, err := ClearReports(time.Now(), Caller{Human: "olivia"})
	if err != nil || cleared != 0 {
		t.Fatalf("cleared %d, err %v; reports are silent, nothing to clear", cleared, err)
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
}

// The default approve list is the decisions a person has to make: a report is
// left out of it and shown only with --reports (todo 8b2f9be8755f).
func TestListHidesReportsByDefault(t *testing.T) {
	isolateNeeds(t)
	asAgent(t, "intake-agent")
	report := raise(t, "--kind", "triage", "--title", "bashy git: unknown flag", "--ref", "todo:fb-1")
	decision := raise(t, "--kind", "decision", "--title", "Ship?", "--option", "a", "--option", "b")
	def, _, err := runApprove(t, "list")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(def, shortID(report)) {
		t.Fatalf("a report is in the default list:\n%s", def)
	}
	if !strings.Contains(def, shortID(decision)) {
		t.Fatalf("the decision is missing from the default list:\n%s", def)
	}
	withReports, _, err := runApprove(t, "list", "--reports")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(withReports, shortID(report)) {
		t.Fatalf("--reports does not show the report:\n%s", withReports)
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
