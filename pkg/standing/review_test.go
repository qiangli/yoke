package standing

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ladder"
)

func TestReviewedStoryStanding(t *testing.T) {
	reviewer, worker := t.TempDir(), t.TempDir()
	t.Setenv("BASHY_HOME", reviewer)
	log, err := ladder.OpenStore(ladder.DefaultStorePath())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := ladder.Event{ID: "delivery", At: now, Season: ladder.SeasonOf(now), Kind: ladder.EventKindDelivery, Agent: "fixture:model-one", Duty: ladder.DutyCode, Points: 2, Sprint: 42, Story: "story", Reviewer: "lead",
		Outcome: ladder.OutcomeScore(ladder.ClassifyDelivery(2, 2, time.Minute, true, 1, false))}
	if err := log.Append(event); err != nil {
		t.Fatal(err)
	}
	run := func(home string, args ...string) []byte {
		t.Helper()
		t.Setenv("BASHY_HOME", home)
		cmd := NewCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetArgs(append(args, "--json"))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	args := []string{"review", "story", "--sprint", "42", "--owner", "maker", "--seat", "agent:desk", "--reviewer", "client", "--artifact", "change/17"}
	partial := run(reviewer, args...)
	path := filepath.Join(worker, "work.json")
	if err := os.WriteFile(path, partial, 0600); err != nil {
		t.Fatal(err)
	}
	signed := run(worker, "sign", "--as", "maker", path)
	var r Record
	if err := json.Unmarshal(signed, &r); err != nil {
		t.Fatal(err)
	}
	if err := r.Verify(); err != nil {
		t.Fatal(err)
	}
	if r.Work.Model != "model-one" || r.Work.Vendor != "fixture" || r.Work.Score != .5 || r.Work.Artifact != "change/17" {
		t.Fatal(r.Work)
	}
	if err := os.WriteFile(path, signed, 0600); err != nil {
		t.Fatal(err)
	}
	var result struct{ Records []Verified }
	if err := json.Unmarshal(run(t.TempDir(), "verify", "--owner", "maker", "--seat", "agent:desk", path), &result); err != nil || len(result.Records) != 1 || result.Records[0].Work != r.Work {
		t.Fatalf("reader: %+v %v", result, err)
	}
	if _, err := reviewedWork([]ladder.Event{event, {Kind: ladder.EventKindCorrection, Supersedes: event.ID}}, 42, "story"); err == nil {
		t.Fatal("superseded review counted")
	}
	event.Outcome = 0
	if _, err := reviewedWork([]ladder.Event{event}, 42, "story"); err == nil {
		t.Fatal("failed work counted")
	}
}
