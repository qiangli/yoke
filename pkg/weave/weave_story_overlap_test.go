package weave

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
)

// S936.2: one read-only report of who else is working where this sprint
// will work, shown the same way by `sprint prune` and at handoff.
func TestSprintOverlapNamesLivePeerCountsStale(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	coordDir := filepath.Join(t.TempDir(), "coord")
	t.Setenv("BASHY_COORD_DIR", coordDir)
	shared := dirtyHygieneRepo(t, "yoke")
	unrelated := dirtyHygieneRepo(t, "elsewhere")

	queueDir, err := weaveQueueDir(shared)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveQueue(queueDir, &weaveQueue{Root: shared, Items: []*weaveItem{
		{ID: 3, Title: "our own run", State: "working"},
		{ID: 15, Title: "git applet", State: "working", Workspace: "/ws/15"},
		{ID: 16, Title: "finished", State: "merged"},
	}}); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Base(queueDir)
	now := time.Now().UTC()
	box := []weaveStoryBox{{StartedAt: now, Cutoff: now.Add(time.Hour), Planned: time.Hour}}
	self := &weaveStory{ID: 936, Column: "doing", StoryRoots: []string{shared},
		Runs:  []sprintRun{{Repo: "yoke", Queue: queue, ID: 3}},
		Lease: &weaveStoryLease{Holder: "me", At: now}, Boxes: box}
	live := &weaveStory{ID: 934, Column: "doing", StoryRoots: []string{shared},
		Lease: &weaveStoryLease{Holder: "peer-live", At: now}, Boxes: box}
	stale := &weaveStory{ID: 886, Column: "doing", StoryRoots: []string{shared},
		Lease: &weaveStoryLease{Holder: "peer-gone", At: now.Add(-72 * time.Hour)}, Boxes: box}
	other := &weaveStory{ID: 900, Column: "doing", StoryRoots: []string{unrelated},
		Lease: &weaveStoryLease{Holder: "peer-unrelated", At: now}, Boxes: box}

	previous := currentBoard
	currentBoard = []*weaveStory{self, live, stale, other}
	t.Cleanup(func() { currentBoard = previous })

	held := func(name string, root string) {
		t.Helper()
		if _, err := coord.Acquire(coordDir, []string{root}, principal.Ref{Name: name}, name+" intent", false); err != nil {
			t.Fatal(err)
		}
	}
	held("peer-live", shared)
	held("peer-unrelated", unrelated)

	before := sprintCheckHygiene(self)
	o := before.Overlap
	if o == nil {
		t.Fatalf("no overlap report: %+v", before)
	}
	// 1. the live peer and its holder are named.
	if len(o.Peers) != 1 || o.Peers[0].Sprint != 934 || o.Peers[0].Holder != "peer-live" {
		t.Fatalf("live peer not named: %+v", o.Peers)
	}
	// 2. the stale peer is counted, never listed.
	if o.StalePeers != 1 {
		t.Fatalf("stale peers = %d, want 1", o.StalePeers)
	}
	text := strings.Join(o.lines(self.ID), "\n")
	if strings.Contains(text, "#886") || strings.Contains(text, "peer-gone") {
		t.Fatalf("stale peer listed by name:\n%s", text)
	}
	// 3. runs in flight, dirty paths and live claims.
	if len(o.Runs) != 1 || !strings.Contains(o.Runs[0], "yoke#15") {
		t.Fatalf("in-flight runs: %+v", o.Runs)
	}
	if len(o.Dirty) != 1 || !strings.Contains(o.Dirty[0], "tracked.txt") {
		t.Fatalf("dirty paths: %+v", o.Dirty)
	}
	if len(o.Claims) != 1 || !strings.Contains(o.Claims[0], "peer-live") {
		t.Fatalf("live claims: %+v", o.Claims)
	}
	// 4. the current sprint and unrelated repos are excluded.
	for _, bad := range []string{"#936", "our own run", "#900", "peer-unrelated", "elsewhere"} {
		if strings.Contains(text, bad) {
			t.Fatalf("report includes %q:\n%s", bad, text)
		}
	}
	// 5. prune and handoff show the same facts; other lines stay.
	var prune bytes.Buffer
	renderSprintHygiene(&prune, before)
	handoff := sprintStateAddendum(self)
	for _, line := range o.lines(self.ID) {
		if !strings.Contains(prune.String(), line) || !strings.Contains(handoff, line) {
			t.Fatalf("line %q not in both prune and handoff:\nprune:\n%s\nhandoff:\n%s", line, prune.String(), handoff)
		}
	}
	if !strings.Contains(prune.String(), "SHARED:") || !strings.Contains(handoff, "UNCLEAN:") {
		t.Fatalf("existing lines lost:\nprune:\n%s\nhandoff:\n%s", prune.String(), handoff)
	}
	// 2 again, over the COMPLETE rendered output: SHARED keeps its
	// attribution but names only the live peer and counts the stale one.
	for name, full := range map[string]string{"prune": prune.String(), "handoff": handoff} {
		if strings.Contains(full, "#886") || strings.Contains(full, "peer-gone") {
			t.Fatalf("%s output names the stale peer:\n%s", name, full)
		}
		if !strings.Contains(full, "SHARED: ") || !strings.Contains(full, "#934 (peer-live)") ||
			!strings.Contains(full, "1 sprint(s) with no live manager") {
			t.Fatalf("%s SHARED line lost its attribution:\n%s", name, full)
		}
	}
	t.Logf("prune output:\n%s\nhandoff output:%s", prune.String(), handoff)
	if strings.Contains(strings.Join(before.Problems, "\n"), "OVERLAP") {
		t.Fatalf("overlap must not become a problem: %+v", before.Problems)
	}
}

// 6. Unavailable overlap data is reported and never blocks a handoff.
func TestSprintOverlapUnavailableNeverBlocks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_COORD_DIR", filepath.Join(notDir, "coord"))
	root := dirtyHygieneRepo(t, "yoke")
	now := time.Now().UTC()
	box := []weaveStoryBox{{StartedAt: now, Cutoff: now.Add(time.Hour), Planned: time.Hour}}
	self := &weaveStory{ID: 1, Column: "doing", StoryRoots: []string{root}, Boxes: box,
		Lease: &weaveStoryLease{Holder: "me", At: now}}
	peer := &weaveStory{ID: 2, Column: "doing", StoryRoots: []string{root}, Boxes: box,
		Lease: &weaveStoryLease{Holder: "peer", At: now}}
	previous := currentBoard
	currentBoard = []*weaveStory{self, peer}
	t.Cleanup(func() { currentBoard = previous })

	hy := sprintCheckHygiene(self)
	if hy.Overlap == nil || len(hy.Overlap.Unavailable) == 0 {
		t.Fatalf("unreadable claims must be named as unavailable: %+v", hy.Overlap)
	}
	if len(hy.Overlap.Peers) != 1 {
		t.Fatalf("the rest of the report must still be shown: %+v", hy.Overlap)
	}
	for _, p := range hy.Problems {
		if strings.Contains(p, "claim") {
			t.Fatalf("unavailable overlap became a blocking problem: %v", hy.Problems)
		}
	}
}
