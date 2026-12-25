package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTodayLegacyQueue(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_HOME", dir)
	q, old, next := transferFixture()
	mintSprintHandles(q)
	now := time.Now()
	id, err := offerReview(q, old, next, "brief", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveQueue(dir, q); err != nil {
		t.Fatal(err)
	}
	type card struct {
		ID                            int64
		UUID, Reviewer, Column, Owner string
		Lease                         *weaveStoryLease
		LeaseEpoch                    uint64 `json:"lease_epoch"`
		Thread                        []weaveComment
	}
	var disk struct{ Stories []card }
	path := filepath.Join(dir, "queue.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	rewrite := func() *weaveQueue {
		t.Helper()
		data, err := json.Marshal(disk)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		restored, err := loadWeaveQueue(dir)
		if err != nil {
			t.Fatal(err)
		}
		return restored
	}
	restored := rewrite()
	if !supervisedBy(restored.Stories[0], old) || restored.Stories[0].AssignedManager != "manager" || confirmReview(restored, next, id, now) != nil {
		t.Fatal("lost live binding or transfer")
	}
	before := disk.Stories[0]
	for _, change := range []func(*card){
		func(c *card) { c.Reviewer = "another" },
		func(c *card) { c.Lease = &weaveStoryLease{Holder: "another"} },
		func(c *card) {
			c.Lease = nil
			c.Thread = []weaveComment{{At: now, Kind: kindStage, Body: "handoff to another: work"}}
		},
		func(c *card) { c.Column = "done" },
		func(c *card) { c.UUID = "replacement" },
		func(c *card) { c.Lease = nil; c.Owner = "another" },
	} {
		disk.Stories[0] = before
		change(&disk.Stories[0])
		r := rewrite()
		if s := r.Stories[0]; s.ReviewerSession != "" || s.AssignedManager != "" || s.Offer != nil || confirmReview(r, next, id, now) == nil {
			t.Fatal("stale binding", s)
		}
	}

	// Transfer has committed. A legacy manager can release and reclaim its
	// own seat repeatedly without replacing the confirmed supervisor.
	current := restored.Stories[0]
	current.Owner = "manager"
	if err := saveWeaveQueue(dir, restored); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	for _, holder := range []string{"manager", "", "manager"} {
		c := &disk.Stories[0]
		c.LeaseEpoch++
		c.Lease = nil
		if holder != "" {
			c.Lease = &weaveStoryLease{Holder: holder}
		}
		s := rewrite().Stories[0]
		if !supervisedBy(s, next) || s.Offer != nil {
			t.Errorf("lost successor at epoch %d with holder %q", c.LeaseEpoch, holder)
		}
	}
}
