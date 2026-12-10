package ask

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/kb"
)

func TestApprovalRuleLifecycle(t *testing.T) {
	precedentSandbox(t)
	t.Chdir(t.TempDir())
	asHuman(t)
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "worker-agent")
	args := []string{"--kind", "decision", "--title", "Which report should we send?",
		"--option", "summary", "--option", "full"}
	id := raise(t, args...)
	r := mustFind(t, id)
	question, options := approvalQuestion(r)
	key := decision.KeyOf(question, options)
	store := kb.Open(kb.DefaultDir())

	asAgent(t, "steward-agent")
	if _, err := Decide(id, Decision{Verdict: VerdictAllow, OptionID: "summary", Reason: "The summary is enough."}, DecideOpts{}); err != nil {
		t.Fatal(err)
	}
	original, _ := LoadDecision(id)
	slug := "approval-rule-" + key
	draft, err := store.Load(slug)
	if err != nil {
		t.Fatal(err)
	}
	if draft.Status != kb.StatusCandidate || draft.RuleKey != key ||
		!strings.HasPrefix(draft.Body, "summary: The summary is enough.\n") ||
		!strings.Contains(draft.Body, question) || !strings.Contains(draft.Body, original.RecordID) {
		t.Fatalf("draft = %+v", draft)
	}
	if p, err := kb.FindRule(r.Requester.Cwd, key); p != nil || err != nil {
		t.Fatalf("candidate reached precedent lookup: %v, %v", p, err)
	}

	asHuman(t)
	if _, err := Override(id, Decision{Verdict: VerdictAllow, OptionID: "summary"}, DecideOpts{Caller: Caller{Human: "olivia"}}); err != nil {
		t.Fatal(err)
	}
	promoted, err := kb.FindRule(r.Requester.Cwd, key)
	if err != nil || promoted == nil || promoted.ID != draft.ID {
		t.Fatalf("validated rule = %+v, %v", promoted, err)
	}
	if _, err := RevokeDelegation(); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "worker-agent")
	replayed := raise(t, args...)
	d, ok := LoadDecision(replayed)
	if !ok || d.Via != ViaPrecedent || d.Precedent != promoted.ID || d.OptionID != "summary" {
		t.Fatalf("page was not cited by precedent: %+v", d)
	}

	t.Run("shared KB without approval history", func(t *testing.T) {
		t.Setenv("BASHY_HOME", t.TempDir())
		d, err := findPrecedent(r)
		if err != nil || d.Precedent != promoted.ID {
			t.Fatalf("page lookup without journal = %+v, %v", d, err)
		}
	})
	asHuman(t)
	if _, err := Override(replayed, Decision{Verdict: VerdictAllow, OptionID: "full"}, DecideOpts{Caller: Caller{Human: "olivia"}}); err != nil {
		t.Fatal(err)
	}
	demoted, err := store.Load(slug)
	if err != nil || demoted.Status != kb.StatusCandidate || demoted.ID != draft.ID {
		t.Fatalf("demoted rule = %+v, %v", demoted, err)
	}
	asAgent(t, "worker-agent")
	before := ownerNotices(t)
	next := raise(t, args...)
	if d, ok := LoadDecision(next); ok || ownerNotices(t) != before+1 {
		t.Fatalf("next request did not reach the owner: %+v", d)
	}
	rows, err := decision.History(key)
	if err != nil {
		t.Fatal(err)
	}
	var transitions []string
	for _, row := range rows {
		if row.Kind == ruleTransition {
			transitions = append(transitions, row.Via+"/"+row.Choice)
			if row.Ref == "" || !strings.Contains(row.Reason, draft.ID) {
				t.Fatalf("transition missing evidence or page: %+v", row)
			}
		}
	}
	if got := strings.Join(transitions, ","); got != "rule-promoted/validated,rule-demoted/candidate" {
		t.Fatalf("transitions = %s", got)
	}
}

func TestApprovalRulePromotionEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gap      time.Duration
		risk     string
		contrary bool
		want     bool
	}{
		{name: "same decider within a day", gap: 23 * time.Hour},
		{name: "same decider after a day", gap: 24 * time.Hour, want: true},
		{name: "non-delegable", gap: 25 * time.Hour, risk: "delete"},
		{name: "contrary answer", gap: 25 * time.Hour, contrary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			precedentSandbox(t)
			t.Chdir(t.TempDir())
			args := []string{"--kind", "decision", "--title", "Should we continue?"}
			if tc.risk != "" {
				args = append(args, "--risk", tc.risk)
			}
			id := raise(t, args...)
			r := mustFind(t, id)
			d := Decision{RecordID: "prior-answer", At: time.Now().Add(-tc.gap), Verdict: VerdictDeny, By: "olivia", Via: ViaHuman}
			opt := DecideOpts{Caller: Caller{Human: "olivia"}}
			if err := decision.Append(approvalRecord(r, d, opt, "")); err != nil {
				t.Fatal(err)
			}
			if tc.contrary {
				d.RecordID, d.Verdict = "contrary-answer", VerdictAllow
				if err := decision.Append(approvalRecord(r, d, opt, "")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := Decide(id, Decision{Verdict: VerdictDeny}, opt); err != nil {
				t.Fatal(err)
			}
			question, options := approvalQuestion(r)
			key := decision.KeyOf(question, options)
			page, err := kb.FindRule(r.Requester.Cwd, key)
			if err != nil || (page != nil) != tc.want {
				t.Fatalf("validated page = %+v, %v", page, err)
			}
			if _, err := kb.Open(os.Getenv("BASHY_KB_DIR")).Load("approval-rule-" + key); err != nil {
				t.Fatal(err)
			}
		})
	}
}
