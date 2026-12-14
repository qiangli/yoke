package weave

import (
	"io"
	"testing"
	"time"
)

func TestReaperNeedsStewardFilesFeedbackOncePerReasonClass(t *testing.T) {
	type capture struct{ verb, class, cause string }
	var captures []capture
	old := weaveFeedbackCapture
	weaveFeedbackCapture = func(_ io.Writer, verb string, _ []string, _ int, class, cause string) {
		captures = append(captures, capture{verb, class, cause})
	}
	defer func() { weaveFeedbackCapture = old }()

	now := time.Now().UTC()
	q := &weaveQueue{Items: []*weaveItem{{
		ID: 4, State: "submitted", CommitsAhead: 2, FinishedAt: now.Add(-2 * time.Hour),
	}}}
	weaveReapPass(q, "", "", now)
	if len(captures) != 1 || captures[0].class != "self-heal" ||
		captures[0].cause != "weave/needs-steward/unmerged" ||
		captures[0].verb != "weave needs-steward unmerged" {
		t.Fatalf("captures = %+v, want one self-heal unmerged filing", captures)
	}
	// Re-reaping the same flagged item, even later, must not file again.
	weaveReapPass(q, "", "", now.Add(time.Hour))
	if len(captures) != 1 {
		t.Fatalf("captures after re-reap = %+v, want still 1", captures)
	}
	// A new reason class files again.
	exit := 1
	q.Items[0].VerifyExit = &exit
	weaveReapPass(q, "", "", now.Add(2*time.Hour))
	if len(captures) != 2 || captures[1].cause != "weave/needs-steward/verify-failed" {
		t.Fatalf("captures after reason change = %+v, want verify-failed filing", captures)
	}
}
