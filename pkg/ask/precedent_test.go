package ask

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/kb"
	"github.com/qiangli/yoke/pkg/room"
)

func precedentSandbox(t *testing.T) {
	t.Helper()
	isolateNeeds(t)
	t.Setenv("BASHY_KB_DIR", t.TempDir())
	asAgent(t, "worker-agent")
}

func ownerNotices(t *testing.T) int {
	t.Helper()
	events, err := room.Timeline(0)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range events {
		if e.Type == room.EventNotify && e.To == "olivia" && strings.Contains(e.Body, "Approval waiting: bashy approve show ") {
			count++
		}
	}
	return count
}

func TestOwnerPrecedentReplaysRecordedAnswer(t *testing.T) {
	precedentSandbox(t)
	args := []string{"--kind", "decision", "--title", "Which check should we run?",
		"--option", "quick", "--option", "full", "--recommend", "quick", "--default", "full"}
	first := raise(t, args...)
	if _, err := Decide(first, Decision{Verdict: VerdictAllow, OptionID: "full"}, DecideOpts{Caller: Caller{Human: "olivia"}}); err != nil {
		t.Fatal(err)
	}
	original, _ := LoadDecision(first)
	second := raise(t, args...)
	d, ok := LoadDecision(second)
	if first == second || !ok || d.By != ViaPrecedent || d.Via != ViaPrecedent ||
		d.Precedent != original.RecordID || d.OptionID != "full" || !d.Allowed() {
		t.Fatalf("second request %s: %+v (first %s, row %s)", second, d, first, original.RecordID)
	}
	question, options := approvalQuestion(mustFind(t, second))
	row, found, err := decision.Lookup(decision.KeyOf(question, options))
	if err != nil || !found || row.Ref != original.RecordID || row.Reverses ||
		row.Decider.ID != ViaPrecedent || row.Decider.Kind != "rule" {
		t.Fatalf("replayed journal row = %+v, %v, %v", row, found, err)
	}
	if got := ownerNotices(t); got != 1 {
		t.Fatalf("fake owner received %d notifications, want 1", got)
	}
	risky := raise(t, append(args, "--risk", "delete")...)
	r := mustFind(t, risky)
	if _, decided := LoadDecision(risky); decided || r.Approval.Need.Precedent != d.RecordID ||
		r.Approval.Need.Recommend != "full" {
		t.Fatalf("risky request lost its owner or recommendation: %+v", r.Approval.Need)
	}
	assertOwnerClimbNotice(t, risky)
}

func TestOwnerPrecedentReadsValidatedKBRules(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		repo         bool
		routeKey     bool
		wantDecision bool
	}{
		{name: "host approval key", status: kb.StatusValidated, wantDecision: true},
		{name: "repo ask-route key", status: kb.StatusValidated, repo: true, routeKey: true, wantDecision: true},
		{name: "candidate", status: kb.StatusCandidate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			precedentSandbox(t)
			dir := os.Getenv("BASHY_KB_DIR")
			if tc.repo {
				root := t.TempDir()
				if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
					t.Fatal(err)
				}
				t.Chdir(root)
				dir = filepath.Join(root, kb.RepoSub)
			}
			const title = "Should we use the shorter checklist?"
			options := []decision.Option{{ID: "yes"}, {ID: "no"}}
			if tc.routeKey {
				options = []decision.Option{{ID: "rule"}, {ID: "kb"}, {ID: "model"}, {ID: "agent"}, {ID: "manager"}, {ID: "person"}}
			}
			// Match the ask-route page as written by that skill.
			page := fmt.Sprintf("---\ntype: rule\nrule_key: %s\nstatus: %s\nid: checklist-rule-id\n---\n\nno: the full checklist is required\n",
				decision.KeyOf(title, options), tc.status)
			pages := filepath.Join(dir, "pages")
			if err := os.MkdirAll(pages, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pages, "checklist.md"), []byte(page), 0600); err != nil {
				t.Fatal(err)
			}
			id := raise(t, "--kind", "decision", "--title", title, "--option", "yes", "--option", "no")
			d, found := LoadDecision(id)
			if found != tc.wantDecision {
				t.Fatalf("decision = %+v, found %v", d, found)
			}
			if tc.wantDecision {
				if d.Verdict != VerdictDeny || d.OptionID != "no" || d.Precedent != "checklist-rule-id" || d.By != ViaPrecedent {
					t.Fatalf("rule decision: %+v", d)
				}
				if got := ownerNotices(t); got != 0 {
					t.Fatalf("fake owner received %d notifications", got)
				}
			} else {
				assertOwnerClimbNotice(t, id)
			}
		})
	}
}

func TestOwnerQuestionWithoutOptionsIsRefused(t *testing.T) {
	precedentSandbox(t)
	_, _, err := runApprove(t, "request", "--kind", "decision", "--title", "Pick a check?", "--check-question")
	if err == nil || !strings.Contains(err.Error(), "needs two or three options") ||
		!strings.Contains(err.Error(), "--option yes --option no --recommend yes --default no") {
		t.Fatalf("question refusal = %v", err)
	}
	if got := ownerNotices(t); got != 0 {
		t.Fatalf("fake owner received %d notifications", got)
	}
	pending, err := PendingNeeds()
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending questions = %v, %v", pending, err)
	}
}

func TestOwnerHandoffChecksPrecedentAfterWaitingAtSteward(t *testing.T) {
	for _, method := range []string{"forward", "climb"} {
		t.Run(method, func(t *testing.T) {
			precedentSandbox(t)
			asHuman(t)
			if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
				t.Fatal(err)
			}
			asAgent(t, "worker-agent")
			id := raise(t, "--kind", "decision", "--title", "Which report should we send?",
				"--option", "summary", "--option", "full")
			r := mustFind(t, id)
			if r.Approval.Need.CurrentLink != "steward" {
				t.Fatalf("initial holder: %s", r.Approval.Need.CurrentLink)
			}
			question, options := approvalQuestion(r)
			if err := decision.Append(decision.Record{
				ID: "prior-report-answer", Kind: decision.Approval, Question: question, Options: options, Choice: "summary",
			}); err != nil {
				t.Fatal(err)
			}

			var err error
			if method == "forward" {
				err = ForwardNeed(id)
			} else {
				err = ClimbPending(r.Approval.Need.NextClimb)
			}
			if err != nil {
				t.Fatal(err)
			}
			if d, found := LoadDecision(id); !found || d.Precedent != "prior-report-answer" || d.OptionID != "summary" {
				t.Fatalf("handoff decision: %+v, found %v", d, found)
			}
			if got := ownerNotices(t); got != 0 {
				t.Fatalf("fake owner received %d notifications", got)
			}
		})
	}
}
