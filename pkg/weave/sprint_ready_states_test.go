package weave

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// addSprintStory files one more open story on the fixture's sprint.
func addSprintStory(t *testing.T, f *sprintLinkStoryFixture, title string) *issue.Issue {
	t.Helper()
	st := todopkg.RepoStore(f.storyRoot)
	it, err := todopkg.Add(st, title, "brief for "+title, "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	it.Sprint = 1
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	return it
}

func storyNow(t *testing.T, f *sprintLinkStoryFixture, id string) *issue.Issue {
	t.Helper()
	it, err := todopkg.ResolveRef(todopkg.RepoStore(f.storyRoot), id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// requirePreparedStories turns the opt-in dispatch gate on for sprint 1.
func requirePreparedStories(t *testing.T, f *sprintLinkStoryFixture) {
	t.Helper()
	if _, stderr, err := f.run(t, "directive", "add", "1", "prepared stories only", "--by", "operator", "--id", "prep", "--preapprove", "require:prepared"); err != nil {
		t.Fatal(stderr)
	}
}

// Preparing is a tool, not a gate: by default a story nobody prepared is
// claimed like any other, and nothing is said about preparing it.
func TestSprintClaimTakesUnpreparedStoryByDefault(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	todoStory := addSprintStory(t, f, "raw")
	out, stderr, err := f.run(t, "claim", "1", todoStory.ID, "--repo", f.storyRoot, "--as", "agent-a")
	if err != nil || strings.Contains(out+stderr, "prepare") {
		t.Fatalf("default claim of an unprepared story: %v %s %s", err, out, stderr)
	}
	if it := storyNow(t, f, todoStory.ID); it.Status != todopkg.StatusAssigned || it.Assignee != "agent-a" {
		t.Fatalf("claimed story: %q %q", it.Status, it.Assignee)
	}
	// Turned on and off again, the gate refuses and then lets go.
	other := addSprintStory(t, f, "another")
	requirePreparedStories(t, f)
	if _, stderr, err := f.run(t, "claim", "1", other.ID, "--repo", f.storyRoot, "--as", "agent-a"); err == nil || !strings.Contains(stderr, "bashy sprint directive rm 1 prep") {
		t.Fatalf("claim with the gate on: want refusal naming how to turn it off, got %v %q", err, stderr)
	}
	if _, stderr, err := f.run(t, "directive", "rm", "1", "prep", "--by", "operator"); err != nil {
		t.Fatal(stderr)
	}
	if _, stderr, err := f.run(t, "claim", "1", other.ID, "--repo", f.storyRoot, "--as", "agent-a"); err != nil {
		t.Fatalf("claim after the gate was turned off: %v %s", err, stderr)
	}
}

// On a sprint that requires prepared stories (directive rule
// require:prepared) dispatch takes only a ready story. A todo story is
// refused with the command that prepares it; a prepared one proceeds; an
// override with a reason proceeds and is recorded on the card.
func TestSprintClaimTakesOnlyReadyStories(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	requirePreparedStories(t, f)
	todoStory := addSprintStory(t, f, "unprepared")

	_, stderr, err := f.run(t, "claim", "1", todoStory.ID, "--repo", f.storyRoot, "--as", "agent-a")
	if err == nil || !strings.Contains(stderr, shortSprintStoryID(todoStory.ID)) || !strings.Contains(stderr, "todo --base-dir "+f.storyRoot+" prepare") {
		t.Fatalf("claim of a todo story: want refusal naming the story and the prepare command, got %v %q", err, stderr)
	}
	if it := storyNow(t, f, todoStory.ID); it.Status != todopkg.StatusTodo || it.Assignee != "" {
		t.Fatalf("refused claim changed the story: %q %q", it.Status, it.Assignee)
	}

	if _, err := todopkg.Prepare(todopkg.RepoStore(f.storyRoot), todoStory.ID, "stand-in-preparer"); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := f.run(t, "claim", "1", todoStory.ID, "--repo", f.storyRoot, "--as", "agent-a"); err != nil {
		t.Fatalf("claim of a ready story: %v %s", err, stderr)
	}
	if it := storyNow(t, f, todoStory.ID); it.Status != todopkg.StatusAssigned || it.Assignee != "agent-a" {
		t.Fatalf("claimed ready story: %q %q", it.Status, it.Assignee)
	}

	// A ready story whose text changed afterwards is refused as stale.
	stale := addSprintStory(t, f, "stale")
	st := todopkg.RepoStore(f.storyRoot)
	if _, err := todopkg.Prepare(st, stale.ID, "stand-in-preparer"); err != nil {
		t.Fatal(err)
	}
	it := storyNow(t, f, stale.ID)
	it.Body = "scope changed after preparing"
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := f.run(t, "claim", "1", stale.ID, "--repo", f.storyRoot, "--as", "agent-a"); err == nil || !strings.Contains(stderr, "text changed") {
		t.Fatalf("claim of a stale ready story: %v %q", err, stderr)
	}

	// The override passes and is recorded.
	override := addSprintStory(t, f, "urgent")
	if _, stderr, err := f.run(t, "claim", "1", override.ID, "--repo", f.storyRoot, "--as", "agent-a", "--unprepared", "outage fix, prepared after"); err != nil {
		t.Fatalf("claim with override: %v %s", err, stderr)
	}
	found := false
	for _, c := range f.sprint(t).Thread {
		if strings.Contains(c.Body, "unprepared override at sprint claim") && strings.Contains(c.Body, "outage fix, prepared after") {
			found = true
		}
	}
	if !found {
		t.Fatal("override not recorded on the card")
	}

	// A yielded story goes back to the queue ready (its record still
	// matches), so the next claim does not need it prepared again.
	if _, stderr, err := f.run(t, "yield", "1", todoStory.ID, "--repo", f.storyRoot, "--as", "agent-a"); err != nil {
		t.Fatalf("yield: %v %s", err, stderr)
	}
	if it := storyNow(t, f, todoStory.ID); it.Status != todopkg.StatusReady || it.Assignee != "" {
		t.Fatalf("yielded prepared story: %q %q", it.Status, it.Assignee)
	}

	// A story already in someone's hands when the gate landed keeps moving.
	if _, stderr, err := f.run(t, "claim", "1", f.story.ID, "--repo", f.storyRoot, "--as", "agent-a", "--force"); err != nil {
		t.Fatalf("re-claim of an assigned story: %v %s", err, stderr)
	}
}

// submit marks the story submitted with who and when; reject returns it to
// doing; a refused accept leaves it submitted; accept makes it done with who
// closed it.
func TestSprintSubmitAcceptRejectStates(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	if _, stderr, err := f.run(t, "submit", "1", f.story.ID, "--repo", f.storyRoot, "--as", "worker", "-m", "go test green"); err != nil {
		t.Fatalf("submit: %v %s", err, stderr)
	}
	it := storyNow(t, f, f.story.ID)
	if it.Status != todopkg.StatusSubmitted || it.SubmittedBy != "worker" || it.Submitted == nil {
		t.Fatalf("after submit: status=%q by=%q at=%v", it.Status, it.SubmittedBy, it.Submitted)
	}

	if _, stderr, err := f.run(t, "reject", "1", f.story.ID, "--repo", f.storyRoot, "-m", "cover the error path"); err != nil {
		t.Fatalf("reject: %v %s", err, stderr)
	}
	if it = storyNow(t, f, f.story.ID); it.Status != todopkg.StatusDoing {
		t.Fatalf("after reject: %q", it.Status)
	}

	if _, stderr, err := f.run(t, "submit", "1", f.story.ID, "--repo", f.storyRoot, "--as", "worker", "-m", "error path covered"); err != nil {
		t.Fatalf("resubmit: %v %s", err, stderr)
	}
	// A refused accept (the caller no longer holds the manager's lease)
	// leaves the story submitted, never done.
	setLeaseHolder := func(holder string) {
		t.Helper()
		if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
			findWeaveStory(q, 1).Lease.Holder = holder
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setLeaseHolder("another-manager")
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating"); err == nil || !strings.Contains(stderr, "current manager") {
		t.Fatalf("accept without the lease: want refusal, got %v %q", err, stderr)
	}
	if it = storyNow(t, f, f.story.ID); it.Status != todopkg.StatusSubmitted || it.Closed != nil {
		t.Fatalf("refused accept changed the story: %q closed=%v", it.Status, it.Closed)
	}
	setLeaseHolder("manager")
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating"); err != nil {
		t.Fatalf("accept: %v %s", err, stderr)
	}
	if it = storyNow(t, f, f.story.ID); it.Status != todopkg.StatusDone || it.ClosedBy != "manager" {
		t.Fatalf("after accept: status=%q closed_by=%q", it.Status, it.ClosedBy)
	}
}

// On a sprint that requires prepared stories, take, start, handoff and assign
// refuse while open stories wait to be prepared, naming each; an override
// passes. Without the requirement (the default) none of them refuses.
func TestSprintSeatGateNamesUnpreparedStories(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	off := f.sprint(t)
	s := f.sprint(t)
	s.Directives = []SprintDirective{{ID: "prep", Text: "prepared stories only", By: "operator", Preapprove: []string{"require:prepared"}}}
	if err := sprintUnpreparedError("sprint take", s, ""); err != nil {
		t.Fatalf("sprint with only an assigned story: %v", err)
	}
	todoStory := addSprintStory(t, f, "unprepared")
	for _, verb := range []string{"sprint take", "sprint start"} {
		if err := sprintUnpreparedError(verb, off, ""); err != nil {
			t.Fatalf("%s with the gate off must not refuse: %v", verb, err)
		}
	}
	if err := sprintDispatchReadyError("sprint handoff", off, todoStory.ID, ""); err != nil {
		t.Fatalf("handoff with the gate off must not refuse: %v", err)
	}
	if err := sprintStoryReadyError("sprint assign", off, f.storyRoot, storyNow(t, f, todoStory.ID), ""); err != nil {
		t.Fatalf("assign with the gate off must not refuse: %v", err)
	}
	if err := sprintStoryReadyError("sprint assign", s, f.storyRoot, storyNow(t, f, todoStory.ID), ""); err == nil || !strings.Contains(err.Error(), "bashy sprint directive rm 1 prep") {
		t.Fatalf("assign with the gate on: want refusal naming how to turn it off, got %v", err)
	}
	if err := sprintUnpreparedError("sprint start", s, ""); err == nil {
		t.Fatal("start with the gate on must refuse an unprepared story")
	}
	err := sprintUnpreparedError("sprint take", s, "")
	if err == nil || !strings.Contains(err.Error(), shortSprintStoryID(todoStory.ID)) || !strings.Contains(err.Error(), "prepare") || !strings.Contains(err.Error(), "--unprepared") || !strings.Contains(err.Error(), "bashy sprint directive rm 1 prep") {
		t.Fatalf("want refusal naming the story and the fix, got %v", err)
	}
	if err := sprintUnpreparedError("sprint take", s, "taking the seat to prepare them"); err != nil {
		t.Fatalf("override: %v", err)
	}
	if err := sprintDispatchReadyError("sprint handoff", s, f.story.ID, ""); err != nil {
		t.Fatalf("handoff of an assigned story: %v", err)
	}
	if err := sprintDispatchReadyError("sprint handoff", s, todoStory.ID, ""); err == nil {
		t.Fatal("handoff of a todo story must be refused")
	}
	if _, err := todopkg.Prepare(todopkg.RepoStore(f.storyRoot), todoStory.ID, "stand-in-preparer"); err != nil {
		t.Fatal(err)
	}
	if err := sprintUnpreparedError("sprint take", s, ""); err != nil {
		t.Fatalf("all stories ready or in flight: %v", err)
	}
}

func TestSprintCardCountsReadyAndSubmitted(t *testing.T) {
	now := time.Now().UTC()
	old, recent := now.Add(-90*time.Minute), now.Add(-5*time.Minute)
	line := sprintStoryStatesLine([]sprintStoryState{
		{Status: todopkg.StatusTodo},
		{Status: todopkg.StatusReady},
		{Status: todopkg.StatusReady, Unprepared: true},
		{Status: todopkg.StatusSubmitted, Submitted: &recent},
		{Status: todopkg.StatusSubmitted, Submitted: &old},
		{Status: todopkg.StatusDone},
	}, now)
	for _, want := range []string{"2 todo", "1 ready", "2 submitted (oldest 1h30m", "1 done"} {
		if !strings.Contains(line, want) {
			t.Fatalf("card line %q missing %q", line, want)
		}
	}
	// The two new states are always shown, so zero waiting is visible too.
	if line := sprintStoryStatesLine([]sprintStoryState{{Status: todopkg.StatusDone}}, now); !strings.Contains(line, "0 ready") || !strings.Contains(line, "0 submitted") {
		t.Fatalf("card line %q must show zero counts", line)
	}
}

// markStoryReady gives a test story a prepare record, in place, so a fixture
// that files and then dispatches a story models a prepared one. Call it after
// the story's text is final.
func markStoryReady(it *issue.Issue) {
	now := time.Now().UTC()
	it.Status = todopkg.StatusReady
	it.PreparedBy = "stand-in-preparer"
	it.Prepared = &now
	it.PreparedDigest = todopkg.StoryDigest(it)
}

// Review finding 1 (declined, see the card): accept keeps its rule — a
// submit entry since the last claim, yield or rejection, or the manager's
// own claim. A worker-held story with no submission is refused, unchanged.
func TestSprintAcceptRequiresSubmission(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	held := addSprintStory(t, f, "held, never submitted")
	markStoryReady(held)
	if _, err := todopkg.RepoStore(f.storyRoot).Save(held); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := f.run(t, "claim", "1", held.ID, "--repo", f.storyRoot, "--as", "agent-a"); err != nil {
		t.Fatalf("claim: %v %s", err, stderr)
	}
	_, stderr, err := f.run(t, "accept", "1", held.ID, "--repo", f.storyRoot, "--no-rating")
	if err == nil || !strings.Contains(stderr, "no submitted delivery evidence") || !strings.Contains(stderr, "bashy sprint submit 1 "+held.ID) {
		t.Fatalf("accept of a held, unsubmitted story: want refusal with the submit command, got %v %q", err, stderr)
	}
	if it := storyNow(t, f, held.ID); it.Status != todopkg.StatusAssigned || it.Closed != nil {
		t.Fatalf("refused accept changed the story: %q closed=%v", it.Status, it.Closed)
	}
	// A story submitted before Sprint 908 (assigned, submit entry on the
	// thread: the fixture's own story) is still accepted.
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating"); err != nil {
		t.Fatalf("accept of a pre-908 submission: %v %s", err, stderr)
	}
}

// Accept implies claim: the manager closes a story nobody claimed in the one
// command, and the card says the manager took it.
func TestSprintAcceptClaimsAnUnclaimedStoryForTheManager(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	open := addSprintStory(t, f, "done by the manager")
	if _, stderr, err := f.run(t, "accept", "1", open.ID, "--repo", f.storyRoot, "--no-rating", "-m", "verified by hand"); err != nil {
		t.Fatalf("accept of an unclaimed story by the manager: %v %s", err, stderr)
	}
	if it := storyNow(t, f, open.ID); it.Status != todopkg.StatusDone || it.Assignee != "manager" || it.ClosedBy != "manager" || it.Closed == nil {
		t.Fatalf("after accept: status=%q assignee=%q closed_by=%q", it.Status, it.Assignee, it.ClosedBy)
	}
	found := false
	for _, c := range f.sprint(t).Thread {
		if strings.Contains(c.Body, " accepted story "+shortSprintStoryID(open.ID)) && strings.Contains(c.Body, "verified by hand") && strings.Contains(c.Body, "unclaimed until now") {
			found = true
		}
	}
	if !found {
		t.Fatal("the acceptance does not record the evidence and that the manager took the story")
	}
}

// A failed card write leaves the story file untouched: accept and submit hold
// their story write (storySave) until the card has committed, so a story never
// reads done or submitted on its own.
func TestStoryUntouchedWhenCardWriteFails(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	// The card is written to queue.json.tmp and renamed; a directory in that
	// place makes every card write fail, whoever runs the test.
	blocker := filepath.Join(f.board, "queue.json.tmp")
	if err := os.Mkdir(blocker, 0o755); err != nil {
		t.Fatal(err)
	}
	before := storyNow(t, f, f.story.ID)

	accept := newSprintAcceptCmd()
	accept.SetContext(context.Background())
	accept.SetOut(io.Discard)
	accept.SetErr(io.Discard)
	if err := accept.Flags().Set("no-rating", "true"); err != nil {
		t.Fatal(err)
	}
	if err := runSprintStoryAccept(accept, 1, f.story.ID, f.storyRoot, "", &weaveOutputFlags{}); err == nil {
		t.Fatal("accept must fail when the card cannot be written")
	}
	if it := storyNow(t, f, f.story.ID); it.Status != before.Status || it.Closed != nil || it.ClosedBy != "" {
		t.Fatalf("failed accept changed the story: status=%q closed=%v by=%q", it.Status, it.Closed, it.ClosedBy)
	}

	submit := newSprintSubmitCmd()
	submit.SetContext(context.Background())
	submit.SetOut(io.Discard)
	submit.SetErr(io.Discard)
	if err := runSprintStorySubmit(submit, 1, f.story.ID, "worker", f.storyRoot, "tests green", &weaveOutputFlags{}); err == nil {
		t.Fatal("submit must fail when the card cannot be written")
	}
	if it := storyNow(t, f, f.story.ID); it.Status != before.Status || it.Submitted != nil || it.SubmittedBy != "" {
		t.Fatalf("failed submit changed the story: status=%q submitted=%v by=%q", it.Status, it.Submitted, it.SubmittedBy)
	}

	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if sprintAcceptanceEvidence(f.sprint(t), f.story.ID) {
		t.Fatal("the card recorded an acceptance it failed to write")
	}
}
