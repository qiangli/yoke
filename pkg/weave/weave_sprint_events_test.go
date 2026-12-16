package weave

import (
	"testing"
)

// The question/answer mapping is the one place where lifecycle meaning is
// read off board text, so it is pinned here: a blocker asks, a later
// comment from someone else answers, anything else is board text.
func TestSprintCommentActionBlockerAsks(t *testing.T) {
	s := &weaveStory{}
	if got := sprintCommentAction(s, "blocker", "alice"); got != sprintActionQuestion {
		t.Fatalf("action = %q, want question", got)
	}
}

func TestSprintCommentActionReplyAnswers(t *testing.T) {
	s := &weaveStory{Thread: []weaveComment{
		{Author: "alice", Kind: "blocker", Body: "stuck on the gate"},
	}}
	if got := sprintCommentAction(s, "note", "bob"); got != sprintActionAnswer {
		t.Fatalf("action = %q, want answer", got)
	}
}

func TestSprintCommentActionOwnNoteSilent(t *testing.T) {
	s := &weaveStory{Thread: []weaveComment{
		{Author: "alice", Kind: "blocker", Body: "stuck on the gate"},
	}}
	if got := sprintCommentAction(s, "note", "alice"); got != "" {
		t.Fatalf("action = %q, want no event for the asker's own note", got)
	}
	if got := sprintCommentAction(&weaveStory{}, "note", "bob"); got != "" {
		t.Fatalf("action = %q, want no event without an open blocker", got)
	}
}

func TestSprintSeatStopsAtBlank(t *testing.T) {
	if attrs := sprintSeatRef("worker", ""); len(attrs) != 0 {
		t.Fatalf("blank seat produced %d attributes, want none", len(attrs))
	}
}
