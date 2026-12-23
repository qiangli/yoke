package weave

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
)

// Story 24380a8d: a review verdict counts for the delivery whose commit it
// names, before or after the submission, within the delivery round. One
// test per contract assertion (chain-of-command A-78 to A-82).

func reviewCommitFixture(t *testing.T) *sprintLinkStoryFixture {
	t.Helper()
	f := newSprintLinkStoryFixture(t, false)
	cat := fleetCatalog()
	if err := cat.SaveTool(fleet.Tool{Name: "review-tool"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "peer", Tool: "review-tool", Model: "opus5"}); err != nil {
		t.Fatal(err)
	}
	return f
}

func verdictEntry(story, verdict, commit string) weaveComment {
	return weaveComment{Author: "peer", Kind: "review", StoryID: story, Body: verdict,
		Review: &sprintReviewVerdict{Vendor: "review-tool", Verdict: verdict, Commit: commit}}
}

func submitEntry(story, commit string) weaveComment {
	return weaveComment{Author: "worker", Kind: kindSubmit, StoryID: story, Body: "delivered", Commit: commit}
}

// A-78, through the CLI: review-result --commit before submit --commit of
// the same commit (abbreviated on one side) counts at acceptance.
func TestSprintVerdictBeforeSubmitSameCommitCounts(t *testing.T) {
	f := reviewCommitFixture(t)
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve", "--commit", "yoke@4b98a45e82d2"); err != nil {
		t.Fatal(stderr)
	}
	t.Setenv("WEAVE_CONDUCTOR", "")
	if _, stderr, err := f.run(t, "submit", "1", f.story.ID, "--as", "worker", "-m", "tests green", "--commit", "yoke@4b98a45e82d21699aa670fdc326c3f3894fc9acb"); err != nil {
		t.Fatal(stderr)
	}
	s := f.sprint(t)
	last := s.Thread[len(s.Thread)-1]
	if !last.submitsStory(f.story.ID) || last.Commit == "" {
		t.Fatalf("submit did not record its commit: %+v", last)
	}
	if err := requireSprintReviewer(s, f.story.ID, "worker", ""); err != nil {
		t.Fatalf("approval of the submitted commit, recorded before the submission, must count: %v", err)
	}
}

// A-79: an approval before the submission naming another commit does not
// count, and the refusal names the review of the submitted commit.
func TestSprintVerdictBeforeSubmitOtherCommitRefused(t *testing.T) {
	f := reviewCommitFixture(t)
	s := f.sprint(t)
	s.Thread = append(s.Thread, verdictEntry(f.story.ID, "approve", "yoke@aaaaaaa1"), submitEntry(f.story.ID, "yoke@bbbbbbb2"))
	err := requireSprintReviewer(s, f.story.ID, "worker", "")
	if err == nil {
		t.Fatal("an approval of another commit counted")
	}
	if !strings.Contains(err.Error(), "--commit yoke@bbbbbbb2") || !strings.Contains(err.Error(), "review-result") {
		t.Fatalf("the refusal must name the review of the submitted commit: %v", err)
	}
	// With no commit on the earlier approval, it does not count either.
	s.Thread = append(s.Thread[:len(s.Thread)-2], verdictEntry(f.story.ID, "approve", ""), submitEntry(f.story.ID, "yoke@bbbbbbb2"))
	if requireSprintReviewer(s, f.story.ID, "worker", "") == nil {
		t.Fatal("an approval naming no commit, recorded before the submission, counted")
	}
}

// A-80: an approval after the submission with no commit counts, as before.
func TestSprintVerdictAfterSubmitWithoutCommitCounts(t *testing.T) {
	f := reviewCommitFixture(t)
	s := f.sprint(t)
	s.Thread = append(s.Thread, submitEntry(f.story.ID, ""), verdictEntry(f.story.ID, "approve", ""))
	if err := requireSprintReviewer(s, f.story.ID, "worker", ""); err != nil {
		t.Fatalf("today's order must keep working: %v", err)
	}
	s.Thread = append(s.Thread[:len(s.Thread)-2], submitEntry(f.story.ID, "yoke@ccccccc3"), verdictEntry(f.story.ID, "approve", ""))
	if err := requireSprintReviewer(s, f.story.ID, "worker", ""); err != nil {
		t.Fatalf("an approval after a submission that names a commit must still count: %v", err)
	}
}

// A-81: a request-changes after an approval of the same commit wins.
func TestSprintVerdictLaterRequestChangesWins(t *testing.T) {
	f := reviewCommitFixture(t)
	s := f.sprint(t)
	s.Thread = append(s.Thread,
		verdictEntry(f.story.ID, "approve", "yoke@ddddddd4"),
		submitEntry(f.story.ID, "yoke@ddddddd4"),
		verdictEntry(f.story.ID, "request-changes", ""))
	if requireSprintReviewer(s, f.story.ID, "worker", "") == nil {
		t.Fatal("a later request-changes must win over the earlier approval")
	}
	s.Thread = append(s.Thread[:len(s.Thread)-3],
		verdictEntry(f.story.ID, "approve", "yoke@ddddddd4"),
		verdictEntry(f.story.ID, "request-changes", "yoke@ddddddd4"),
		submitEntry(f.story.ID, "yoke@ddddddd4"))
	if requireSprintReviewer(s, f.story.ID, "worker", "") == nil {
		t.Fatal("a request-changes on the same commit, recorded before the submission, must win")
	}
}

// A-82: a verdict from an earlier delivery round never counts.
func TestSprintVerdictEarlierRoundNeverCounts(t *testing.T) {
	f := reviewCommitFixture(t)
	s := f.sprint(t)
	boundary := weaveComment{Author: "conductor", Kind: kindSystem, Body: "conductor rejected story " + shortSprintStoryID(f.story.ID) + ": redo"}
	s.Thread = append(s.Thread,
		verdictEntry(f.story.ID, "approve", "yoke@eeeeeee5"),
		boundary,
		submitEntry(f.story.ID, "yoke@eeeeeee5"))
	if requireSprintReviewer(s, f.story.ID, "worker", "") == nil {
		t.Fatal("an approval from before a rejection counted for the next round")
	}
}

func TestSameReviewCommit(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"yoke@4b98a45e", "yoke@4b98a45e82d21699aa670fdc326c3f3894fc9acb", true},
		{"4b98a45e", "yoke@4B98A45E82D2", true},
		{"yoke@4b98a45e", "bashy@4b98a45e", false},
		{"4b98a4", "4b98a45e82", false}, // too short
		{"", "4b98a45e82", false},
		{"yoke@main", "yoke@main", false}, // not a hash
		{"aaaaaaa1", "bbbbbbb2", false},
	} {
		if got := sameReviewCommit(c.a, c.b); got != c.want {
			t.Errorf("sameReviewCommit(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}

// A reviewer can approve a candidate while the worker is integrating it.
// Reusing the verification note must not carry approval to another commit.
func TestSprintSubmitSameEvidenceChangedCommit(t *testing.T) {
	f := reviewCommitFixture(t)
	id := f.story.ID
	submit := func(commit string) {
		t.Helper()
		if _, stderr, err := f.run(t, "submit", "1", id, "--as", "worker", "-m", "tests green", "--commit", commit); err != nil {
			t.Fatal(stderr)
		}
	}
	const first, second = "yoke@aaaaaaa1", "yoke@bbbbbbb2"
	submit(first)
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", id, "--verdict", "approve", "--commit", first); err != nil {
		t.Fatal(stderr)
	}
	t.Setenv("WEAVE_CONDUCTOR", "")
	before := len(f.sprint(t).Thread)
	submit(first)
	if len(f.sprint(t).Thread) != before {
		t.Fatal("retry of reviewed candidate created another submission")
	}
	submit(second)
	submit("  " + second + " ")
	s := f.sprint(t)
	if len(s.Thread) != before+1 || s.Thread[before].Commit != second {
		t.Fatalf("expected one new submission of %s, got %+v", second, s.Thread[before:])
	}
	if err := requireSprintReviewer(s, id, "worker", ""); err == nil || !strings.Contains(err.Error(), "--commit "+second) {
		t.Fatalf("expected review of replacement commit, got %v", err)
	}
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", id, "--verdict", "approve", "--commit", second); err != nil {
		t.Fatal(stderr)
	}
	if err := requireSprintReviewer(f.sprint(t), id, "worker", ""); err != nil {
		t.Fatalf("review of replacement commit failed: %v", err)
	}
	submit(first)
	s = f.sprint(t)
	if latest := s.Thread[len(s.Thread)-1]; latest.Commit != first || !latest.submitsStory(id) {
		t.Fatal("return to the original revision was mistaken for a retry")
	}
}

func TestSprintSubmitWrapperKeepsExplicitRevision(t *testing.T) {
	f := reviewCommitFixture(t)
	id := f.story.ID
	submit := func(note, commit string) {
		t.Helper()
		if _, stderr, err := f.run(t, "submit", "1", id, "--as", "worker", "-m", note, "--commit", commit); err != nil {
			t.Fatal(stderr)
		}
	}
	submit("tests green", "aaaaaaa1")
	before := len(f.sprint(t).Thread)
	wrapper := "weave worker Story-ID: " + id + "; verify: tests green"
	submit(wrapper, "")
	if len(f.sprint(t).Thread) != before {
		t.Fatal("unversioned terminal wrapper duplicated the manual submission")
	}
	submit(wrapper, "bbbbbbb2")
	submit(wrapper, "bbbbbbb2")
	s := f.sprint(t)
	if len(s.Thread) != before+1 || s.Thread[before].Commit != "bbbbbbb2" {
		t.Fatalf("expected exactly one versioned wrapper submission, got %+v", s.Thread[before:])
	}
}
