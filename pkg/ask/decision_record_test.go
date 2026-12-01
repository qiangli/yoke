package ask

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/decision"
)

func TestDecisionRecordAfterRetention(t *testing.T) {
	isolateApprovals(t)
	asHuman(t)
	r, err := Raise(ApprovalSpec{Source: SourceACP, Prompt: "Apply the edit?", Options: []ApprovalOption{{ID: "once", Name: "Apply once"}, {ID: "reject", Name: "Reject"}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Decide(r.ID, Decision{Verdict: VerdictAllow, OptionID: "once", Reason: "reviewed"}, DecideOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Decide(r.ID, Decision{Verdict: VerdictDeny}, DecideOpts{}); !errors.Is(err, ErrDecided) {
		t.Fatal(err)
	}
	// Age the queue decision while preserving the actual row at decision time.
	path := filepath.Join(requestDir(r.ID), decisionFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored storedDecision
	if err = json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	stored.At = stored.At.Add(-2 * DecisionRetention)
	if err = replaceDecision(requestDir(r.ID), stored); err != nil {
		t.Fatal(err)
	}
	if _, err = List(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("decision was not reaped", err)
	}
	path, err = decision.Path()
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got decision.Record
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != "approval" || got.Schema != decision.Schema || got.Question != r.Prompt || len(got.Options) != 2 || got.Options[0].Label != "Apply once" || got.Choice != "once" || got.Replay["verdict"] != "allow" || !got.Labelled || got.Links.ApprovalID != r.ID || got.Reason != "reviewed" || got.Decider.ID != stored.By || got.Key != decision.KeyOf(" Apply  the edit? ", got.Options) {
		t.Fatalf("retained row: %+v", got)
	}
}

func TestDecisionRecordRecoversAfterArchiveFailure(t *testing.T) {
	isolateApprovals(t)
	home := os.Getenv("BASHY_HOME")
	blocker := filepath.Join(home, "decisions")
	if err := os.WriteFile(blocker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r, err := Raise(ApprovalSpec{Source: SourceConfirm, Prompt: "Continue?"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Decide(r.ID, Decision{Verdict: VerdictDeny}, DecideOpts{Via: ViaTimeout})
	if err == nil {
		t.Fatal("archive failure hidden")
	}
	if err = os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	_, err = Decide(r.ID, Decision{Verdict: VerdictAllow}, DecideOpts{})
	if !errors.Is(err, ErrDecided) {
		t.Fatal(err)
	}
	path, _ := decision.Path()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var row decision.Record
	if err = json.Unmarshal(data, &row); err != nil || row.Choice != "deny" || row.Labelled || row.Decider.Version == "" {
		t.Fatalf("recovered row %+v, %v", row, err)
	}
}

func TestDecisionRecordReversal(t *testing.T) {
	isolateNeeds(t)
	id := raise(t, "--kind", "decision", "--title", "Pick", "--option", "a", "--option", "b")
	if _, _, err := runApprove(t, "allow", id, "--option", "a"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runApprove(t, "allow", id, "--option", "b", "--override", "--reason", "reconsidered"); err != nil {
		t.Fatal(err)
	}
	path, _ := decision.Path()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	var original, reversal decision.Record
	if err = dec.Decode(&original); err != nil {
		t.Fatal(err)
	}
	if err = dec.Decode(&reversal); err != nil {
		t.Fatal(err)
	}
	if original.Choice != "a" || reversal.Choice != "b" || !reversal.Labelled || !reversal.Reverses || reversal.Ref != original.ID || reversal.ID == original.ID || reversal.Key != original.Key {
		t.Fatalf("original %+v reversal %+v", original, reversal)
	}
}

func TestListKeepsExpiredApprovalWhenArchiveUnwritable(t *testing.T) {
	isolateApprovals(t)
	expired, err := Raise(ApprovalSpec{Source: SourceConfirm, Prompt: "Expired?"})
	if err != nil {
		t.Fatal(err)
	}
	active, err := Raise(ApprovalSpec{Source: SourceConfirm, Token: "active", Prompt: "Pending?"})
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-2 * DecisionRetention)
	pending := storedDecision{Decision: Decision{At: at, Verdict: VerdictDeny}, Journal: &decision.Record{ID: expired.ID, At: at}}
	if err := replaceDecision(requestDir(expired.ID), pending); err != nil {
		t.Fatal(err)
	}
	// A file at the directory path blocks writes even under a privileged test user.
	if err := os.WriteFile(filepath.Join(os.Getenv("BASHY_HOME"), "decisions"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := List()
	if err != nil || len(got) != 1 || got[0].ID != active.ID {
		t.Fatalf("List() = %v, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(requestDir(expired.ID), decisionFile)); err != nil {
		t.Fatal(err)
	}
}

func TestAlreadyArchivedSkipsMalformedLine(t *testing.T) {
	isolateApprovals(t)
	path, err := decision.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("broken\n"+`{"id":"saved"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"saved": true, "missing": false} {
		got, err := alreadyArchived(id)
		if got != want || err != nil {
			t.Fatalf("alreadyArchived(%q) = %v, %v", id, got, err)
		}
	}
}
