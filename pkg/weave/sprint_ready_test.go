package weave

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSprintReady(t *testing.T) {
	board, _ := defaultFixture(t)
	root := t.TempDir()
	original := gitInitCommit(t, root, "feature", "one")
	installed := gitInitCommit(t, root, "feature", "two")
	future := gitInitCommit(t, root, "feature", "three")
	t.Setenv("BASHY_SRC_COMMIT", installed)
	card := func(id int64, sha string) *weaveStory {
		return &weaveStory{ID: id, Title: "release", Acceptance: "Try the feature", Column: "done", StoryRoots: []string{root}, Thread: []weaveComment{
			{Kind: kindSubmit, StoryID: "abc123456789", EvidenceRef: "commit " + future},
			{Kind: "decision", Body: "reviewer rejected story abc12345"},
			{Kind: kindSubmit, StoryID: "abc123456789", EvidenceRef: "commit " + sha},
			{Kind: kindSubmit, StoryID: "123456789abc", EvidenceRef: "commit " + future},
			{Kind: "decision", Author: "reviewer", Body: "reviewer accepted story abc12345: Story-ID: abc123456789 verified " + installed[:10]},
		}}
	}
	active := card(3, original)
	active.Column = "doing"
	if err := saveWeaveQueue(board, &weaveQueue{Stories: []*weaveStory{card(1, original[:8]), card(2, future), active}}); err != nil {
		t.Fatal(err)
	}
	list := func() map[int64]ReadySprint {
		t.Helper()
		out, code := runSprint(t, "ready", "--json")
		if code != 0 {
			t.Fatalf("ready (%d): %s", code, out)
		}
		var env struct {
			Result struct{ Sprints []ReadySprint }
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatalf("ready: %v %s", err, out)
		}
		got := map[int64]ReadySprint{}
		for _, r := range env.Result.Sprints {
			got[r.ID] = r
		}
		return got
	}
	got := list()
	if len(got) != 2 || !got[1].Contained || got[1].Acceptance != "Try the feature" || got[1].Title != "release" || got[2].Contained || strings.Join(got[2].Missing, ",") != future || got[2].Command != "bashy update" {
		t.Fatalf("ready: %+v", got)
	}
	if out, code := runSprint(t, "ready", "1", "--tested"); code != 0 {
		t.Fatalf("mark: %s", out)
	}
	if got := list(); len(got) != 1 || got[2].Title != "release" {
		t.Fatalf("tested: %+v", got)
	}
	q, err := loadWeaveQueue(board)
	if err != nil || findWeaveStory(q, 1).Thread[5].Kind != "tested" {
		t.Fatalf("thread: %v %v", q, err)
	}
}

func TestSprintReadyPinnedModule(t *testing.T) {
	board, _ := defaultFixture(t)
	root := t.TempDir()
	yoke := filepath.Join(root, "yoke")
	past := gitInitCommit(t, yoke, "feature", "one")
	pinned := gitInitCommit(t, yoke, "feature", "two")
	installed := gitInitCommit(t, filepath.Join(root, "bashy"), "go.mod", "module example/bashy\nrequire github.com/qiangli/yoke v0.0.0-20260101000000-"+pinned[:12]+"\n")
	umbrella := gitInitCommit(t, root, "README", "fixture")
	future := gitInitCommit(t, yoke, "feature", "three")
	t.Setenv("BASHY_SRC_COMMIT", installed)
	s := &weaveStory{ID: 1, Title: "release", Column: "done", StoryRoots: []string{root}, Thread: []weaveComment{
		{Kind: "decision", Author: "reviewer", Body: "reviewer accepted story abc12345: yoke " + past[:8] + ", bashy " + installed + ", umbrella " + umbrella},
	}}
	if err := saveWeaveQueue(board, &weaveQueue{Stories: []*weaveStory{s}}); err != nil {
		t.Fatal(err)
	}
	out, code := runSprint(t, "ready")
	if code != 0 || strings.Contains(out, "bashy update") || !strings.Contains(out, "release") {
		t.Fatalf("ready: %s", out)
	}
	s.Thread[0].Body += " yoke " + future[:8]
	if err := saveWeaveQueue(board, &weaveQueue{Stories: []*weaveStory{s}}); err != nil {
		t.Fatal(err)
	}
	out, code = runSprint(t, "ready")
	if code != 0 || !strings.Contains(out, "bashy update") || !strings.Contains(out, future[:8]) {
		t.Fatalf("ready: %s", out)
	}
}

// Accepted evidence names agents and todos too (Sprint 968). An agent session
// id and a todo id are hex words the length of a short commit, and both were
// listed as missing commits on Sprint 964 and Sprint 793, so a sprint whose
// every commit was installed read as outside the build. The entries below are
// those threads, shortened.
func TestAcceptedCommitsAreCommits(t *testing.T) {
	thread := []weaveComment{
		{Kind: kindSubmit, StoryID: "d1d24fe22ca5", EvidenceRef: "yoke 195b6bf92d714b9301fad69bf33788368321f0f9 pushed to yoke main. Coordinated with codex-e28cfe3b and agy-0a51a929 over mb before the push; no pins moved yet."},
		{Kind: kindSubmit, StoryID: "796c59f7110d", EvidenceRef: "Contract first: bashy 667f6687. Remaining surfaces stay on backlog todo 483809ec150e per plan."},
		{Kind: kindSubmit, StoryID: "61df56bd0001", EvidenceRef: "yoke bae63c6c, bashy 1b277b9d, umbrella c900c84d"},
		{Kind: "decision", Author: "muse", Body: "muse accepted story d1d24fe2: Accepted on manager-run evidence: yoke e1aff3e4 (195b6bf9 in final pins)"},
		{Kind: "decision", Author: "muse", Body: "muse accepted story 796c59f7: Accepted: contract first"},
		{Kind: "decision", Author: "reviewer", Body: "reviewer accepted story 61df56bd: Accepted once via codex on the gate host per claude-44adbcd5"},
	}
	want := []string{"195b6bf9", "195b6bf92d714b9301fad69bf33788368321f0f9", "1b277b9d", "667f6687", "bae63c6c", "c900c84d", "e1aff3e4"}
	if got := acceptedCommits(thread); !slices.Equal(got, want) {
		t.Fatalf("accepted commits:\n got %v\nwant %v", got, want)
	}
}
