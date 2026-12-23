package bus

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/prune"
)

// Story 9b2455a99009 fixture board (all timestamps relative to now):
//
//	seq 1  alice  broadcast, 30d old
//	seq 2  bob    directed to dave, 30d old, dave has read it
//	seq 3  carol  directed to erin, 30d old, erin has NOT read it
//	seq 4  bob    broadcast, 30d old
//	seq 5  alice  broadcast, 1h old
func pruneFixtureBoard(t *testing.T) {
	t.Helper()
	boardInTempHome(t)
	disableAutoRotation(t)
	old := time.Now().Add(-30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	young := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	posts := []Post{
		{From: "alice", Body: "old broadcast one", At: old},
		{From: "bob", To: "dave", Body: "old directed, read", At: old},
		{From: "carol", To: "erin", Body: "old directed, unread", At: old},
		{From: "bob", Body: "old broadcast two", At: old},
		{From: "alice", Body: "young broadcast", At: young},
	}
	for _, p := range posts {
		if _, err := PostMessageSeq(p); err != nil {
			t.Fatalf("fixture post: %v", err)
		}
	}
	// dave, the only active reader, has read everything addressed or
	// broadcast to him (through seq 5). erin has never read anything,
	// so her directed post at seq 3 is protected by condition 3 alone.
	if err := MarkSeen("dave", 5); err != nil {
		t.Fatal(err)
	}
}

func seqsOf(items []prune.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// Preview: every filter, and an unread directed post is never a candidate.
func TestMBPrunePreviewFilters(t *testing.T) {
	pruneFixtureBoard(t)
	p := &MBPruner{}
	ctx := context.Background()

	items, err := p.DryRun(ctx, prune.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seqsOf(items), ","); got != "mb:1,mb:2,mb:4" {
		t.Fatalf("default candidates = %s, want mb:1,mb:2,mb:4 (unread directed mb:3 and young mb:5 excluded)", got)
	}

	items, err = p.DryRun(ctx, prune.Options{Author: "bob"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seqsOf(items), ","); got != "mb:2,mb:4" {
		t.Fatalf("author=bob candidates = %s, want mb:2,mb:4", got)
	}

	items, err = p.DryRun(ctx, prune.Options{Audience: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seqsOf(items), ","); got != "mb:1,mb:4" {
		t.Fatalf("audience=all candidates = %s, want mb:1,mb:4", got)
	}

	items, err = p.DryRun(ctx, prune.Options{Audience: "dave"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seqsOf(items), ","); got != "mb:2" {
		t.Fatalf("audience=dave candidates = %s, want mb:2", got)
	}

	items, err = p.DryRun(ctx, prune.Options{BeforeSeq: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(seqsOf(items), ","); got != "mb:1,mb:2" {
		t.Fatalf("before-seq=4 candidates = %s, want mb:1,mb:2", got)
	}

	// Even naming erin's post directly by every filter at once, an
	// unread directed post is not eligible.
	items, err = p.DryRun(ctx, prune.Options{Author: "carol", Audience: "erin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unread directed post became a candidate: %v", seqsOf(items))
	}
}

// Apply archives exactly the preview, never renumbers, and the next
// post's sequence cannot collide with a survivor.
func TestMBPruneApplyMatchesPreviewAndKeepsSequences(t *testing.T) {
	pruneFixtureBoard(t)
	p := &MBPruner{}
	ctx := context.Background()

	items, err := p.DryRun(ctx, prune.Options{})
	if err != nil {
		t.Fatal(err)
	}
	counts, err := p.Apply(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Removed != 3 {
		t.Fatalf("removed = %d, want 3", counts.Removed)
	}
	live, err := Posts()
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 2 || live[0].Seq != 3 || live[1].Seq != 5 {
		t.Fatalf("live after prune = %+v, want seqs 3 and 5 untouched", live)
	}
	// The archived posts are in the monthly archive, seqs intact.
	data, err := os.ReadFile(archiveMonthPathFor(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"seq":1`, `"seq":2`, `"seq":4`} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("archive missing %s:\n%s", want, data)
		}
	}
	// A new post gets a fresh sequence above every survivor.
	seq, err := PostMessageSeq(Post{From: "alice", Body: "after prune"})
	if err != nil {
		t.Fatal(err)
	}
	if seq != 6 {
		t.Fatalf("new post seq = %d, want 6 (no reuse, no collision)", seq)
	}
}

// Running the command end to end on the fixture store: preview, then
// --apply, then a second preview that finds nothing left to do.
func TestMBPruneCommandOnFixtureStore(t *testing.T) {
	pruneFixtureBoard(t)
	run := func(args ...string) string {
		cmd := NewMessageBoardCmd()
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("mb %v: %v\n%s", args, err, out.String())
		}
		return out.String()
	}
	preview := run("prune")
	if !strings.Contains(preview, "mb:1") || !strings.Contains(preview, "apply with --apply") {
		t.Fatalf("preview output:\n%s", preview)
	}
	if live, _ := Posts(); len(live) != 5 {
		t.Fatalf("preview removed posts: %d live", len(live))
	}
	applied := run("prune", "--apply")
	if !strings.Contains(applied, "removed 3 item(s)") {
		t.Fatalf("apply output:\n%s", applied)
	}
	if again := run("prune"); !strings.Contains(again, "0 item(s)") {
		t.Fatalf("second preview should be empty:\n%s", again)
	}
}
