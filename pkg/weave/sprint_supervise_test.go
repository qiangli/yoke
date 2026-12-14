package weave

import (
	"strings"
	"testing"
	"time"
)

func TestSupervisionHistory(t *testing.T) {
	now := time.Now()
	sample := &weaveStory{ID: 1, Reviewer: "planner", Column: "done", StoryRoots: []string{"repo"}, Thread: []weaveComment{
		{Kind: kindStage, Author: "planner", At: now, Body: "handoff to worker: implement"},
		{Kind: kindStage, Author: "other", At: now.Add(time.Minute), Body: "handoff to planner: unrelated"},
		{Kind: kindStage, Author: "worker", At: now.Add(2 * time.Minute), Body: "handoff to stranger: unrelated"},
		{Kind: kindStage, Author: "worker", At: now.Add(7 * time.Minute), Body: "handoff to planner: ready"},
	}}
	q := &weaveQueue{Stories: []*weaveStory{sample}}
	target := &weaveStory{ID: 2, StoryRoots: []string{"repo"}}
	if got := supervisionHistory(q, target); !strings.Contains(got, "7m0s") {
		t.Fatal(got)
	}
	target.StoryRoots = []string{"other"}
	if got := supervisionHistory(q, target); !strings.Contains(got, "no measured") {
		t.Fatal(got)
	}
}
