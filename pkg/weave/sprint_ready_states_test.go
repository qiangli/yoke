package weave

import (
	"errors"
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

// Sprint 908: dispatch takes only a ready story. A todo story is refused with
// the command that prepares it; a prepared one proceeds; an override with a
// reason proceeds and is recorded on the card.
func TestSprintClaimTakesOnlyReadyStories(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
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

// take, start and handoff refuse a sprint whose open stories wait to be
// prepared, naming each; an override passes.
func TestSprintSeatGateNamesUnpreparedStories(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	s := f.sprint(t)
	if err := sprintUnpreparedError("sprint take", s, ""); err != nil {
		t.Fatalf("sprint with only an assigned story: %v", err)
	}
	todoStory := addSprintStory(t, f, "unprepared")
	err := sprintUnpreparedError("sprint take", s, "")
	if err == nil || !strings.Contains(err.Error(), shortSprintStoryID(todoStory.ID)) || !strings.Contains(err.Error(), "prepare") || !strings.Contains(err.Error(), "--unprepared") {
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

// markStoryReady gives a test story the prepare record dispatch requires, in
// place, so a fixture that files and then dispatches a story models a
// prepared one. Call it after the story's text is final.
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

// Review finding 2: a story saved inside a card mutation is restored when
// the card does not commit, so it never reads done (or submitted) alone.
func TestStoryRollbackRestoresWhenCardFails(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	st := todopkg.RepoStore(f.storyRoot)
	it := storyNow(t, f, f.story.ID)
	before := *it
	now := time.Now().UTC()
	it.Status, it.Closed, it.ClosedBy = todopkg.StatusDone, &now, "manager"
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	wrote := it // the in-memory record, as accept and submit keep it
	cardErr := errors.New("card write failed")
	// Someone else changed the story in between: it is left alone.
	concurrent := *wrote
	concurrent.Body = "edited by another agent"
	if _, err := st.Save(&concurrent); err != nil {
		t.Fatal(err)
	}
	if err := (storyRollback{root: f.storyRoot, before: &before, wrote: *wrote}).undo(cardErr); !errors.Is(err, cardErr) || !strings.Contains(err.Error(), "NOT restored") {
		t.Fatalf("undo over a concurrent edit: %v", err)
	}
	if got := storyNow(t, f, f.story.ID); got.Body != "edited by another agent" || got.Status != todopkg.StatusDone {
		t.Fatalf("concurrent edit clobbered: %q %q", got.Status, got.Body)
	}
	// Nothing changed in between: the prior record is restored.
	if _, err := st.Save(wrote); err != nil {
		t.Fatal(err)
	}
	if err := (storyRollback{root: f.storyRoot, before: &before, wrote: *wrote}).undo(cardErr); !errors.Is(err, cardErr) {
		t.Fatalf("undo must return the card error, got %v", err)
	}
	if got := storyNow(t, f, f.story.ID); got.Status != before.Status || got.Closed != nil || got.ClosedBy != "" {
		t.Fatalf("story not restored: %q closed=%v by=%q", got.Status, got.Closed, got.ClosedBy)
	}
	if err := (storyRollback{}).undo(nil); err != nil {
		t.Fatal(err)
	}
}
