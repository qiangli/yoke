package weave

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/room"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestHandoffPendingMailKeepsLease(t *testing.T) {
	scorecardEndFixture(t)
	if err := bus.AppendPending("Ada", bus.Pending{Seq: 1, TS: time.Now().UTC().Format(time.RFC3339Nano), To: "conductor:1", Body: "open question"}); err != nil {
		t.Fatal(err)
	}
	out, code := runSprint(t, "handoff", "1", "--to", "planner", "-m", "ready")
	s, err := sprintOwnerSnapshot(1)
	if err != nil {
		t.Fatal(err)
	}
	if s.Lease == nil || s.Lease.Holder != "Ada" {
		t.Fatal("refused handoff lost the lease")
	}
	if code == 0 || !strings.Contains(out, "bashy bus pending --as Ada") || !strings.Contains(out, "lease was not released") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestSprintReviewLoop(t *testing.T) {
	sprintReviewLoop(t, false)
}

func TestReviewerTakesSeatFromInstance(t *testing.T) {
	sprintReviewLoop(t, true)
}

func sprintReviewLoop(t *testing.T, instance bool) {
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME"} {
		t.Setenv(key, home)
	}
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("BASHY_SPRINT_ENFORCE", "should")
	t.Setenv(sprintLeaseTokenEnv, "")
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	seedLiveAgent(t, "planner")
	seedLiveAgent(t, "builder")
	if err := room.Join(room.Card{ID: "session-b", Nick: "session-b", PID: os.Getpid(), Mode: "interactive", Caps: []string{"steer-inbox:chat-steer-fake"}}); err != nil {
		t.Fatal(err)
	}
	root := mustStoryRoot(t)
	t.Setenv("BASHY_COORD_DIR", t.TempDir())
	hold := func() {
		if _, err := coord.Acquire(coord.DefaultDir(), []string{root}, coord.Self(), "work", false); err != nil {
			t.Fatal(err)
		}
	}
	released := func() {
		t.Helper()
		claims, err := coord.List(coord.DefaultDir())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range claims {
			if c.Resource == "" {
				t.Errorf("still held: %s", c.Project)
			}
		}
	}
	hold()
	run := func(args ...string) string {
		t.Helper()
		out, code := runSprint(t, args...)
		if code != 0 {
			t.Fatalf("%v: %s", args, out)
		}
		return out
	}
	run("add", "loop")
	run("start", "1", "--owner", "planner", "--for", "1h")
	store := todopkg.RepoStore(root)
	it, err := todopkg.Add(store, "work", "", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	it.Sprint = 1
	markStoryReady(it) // prepared; dispatch requires it only on a require:prepared sprint
	if _, err = store.Save(it); err != nil {
		t.Fatal(err)
	}
	other, err := todopkg.Add(store, "other", "", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	other.Sprint = 1
	markStoryReady(other) // prepared; dispatch requires it only on a require:prepared sprint
	if _, err = store.Save(other); err != nil {
		t.Fatal(err)
	}
	run("track", "1")
	if out, code := runSprint(t, "handoff", "1", "--to", "builder", "--reviewer", "builder", "-m", "work"); code == 0 || !strings.Contains(out, "distinct") {
		t.Fatalf("self-review handoff: %s", out)
	}
	out := run("handoff", "1", "--to", "session-b", "--todo", it.ID, "--reviewer", "planner", "-m", "implement the plan")
	if !strings.Contains(out, "pending: check with bashy chat sessions") || strings.Contains(out, "--enter") {
		t.Error(out)
	}
	released()
	dir, _ := sprintStoreDir()
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := findWeaveStory(q, 1)
	if !strings.Contains(s.Continuity, it.ID) || !strings.Contains(s.Continuity, "session-b") || !strings.Contains(s.Continuity, "implement the plan") {
		t.Fatal(s.Continuity)
	}
	check := func(to, body string) {
		t.Helper()
		posts, err := bus.Posts()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range posts {
			if p.To == to && strings.Contains(p.Body, body) {
				return
			}
		}
		t.Errorf("missing %s for %s: %+v", body, to, posts)
	}
	check("chat-steer-fake", "implement the plan")
	t.Setenv("WEAVE_CONDUCTOR", "builder")
	run("take", "1", "--owner", "builder")
	run("claim", "1", it.ID, "--owner", "builder")
	run("claim", "1", other.ID, "--owner", "builder")
	hold()
	run("submit", "1", other.ID, "--as", "builder", "-m", "first delivery")
	claims, err := coord.List(coord.DefaultDir())
	if err != nil {
		t.Fatal(err)
	}
	held := false
	for _, c := range claims {
		if c.Resource == "" && coord.SameHolder(c.Holder, coord.Self()) {
			held = true
		}
	}
	if !held {
		t.Fatal("premature release while another story is open")
	}
	run("submit", "1", it.ID, "--as", "builder", "-m", "tests green")
	released()
	check("planner", "sprint review-result 1")
	if out, code := runSprint(t, "accept", "1", it.ID, "--no-rating"); code == 0 || !strings.Contains(out, "bashy sprint review 1 "+it.ID) {
		t.Fatalf("missing review: %s", out)
	}
	if out, code := runSprint(t, "review-result", "1", "--story", it.ID, "--verdict", "approve"); code == 0 || !strings.Contains(out, "own story") {
		t.Fatalf("self review: %s", out)
	}
	run("handoff", "1", "--to", "planner", "-m", "ready for review")
	check("planner", "ready for review")
	if out, code := runSprint(t, "end", "1", "--no-scorecard"); code == 0 || !strings.Contains(out, "bashy sprint take 1 --owner") {
		t.Fatalf("end after handoff: %s", out)
	}
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	if instance {
		t.Setenv("WEAVE_CONDUCTOR", "")
		t.Setenv("BASHY_AGENT_ID", "claude-11111111")
		t.Setenv("BASHY_AGENT", "")
		t.Setenv("BASHY_INSTANCE_UUID", "11111111-2222-5333-8444-555555555555")
		t.Setenv("BASHY_SESSION_CLAIM", "sha256:planner-session")
	}
	run("take", "1", "--owner", "planner")
	approveFixtureStory(t, it.ID)
	approveFixtureStory(t, other.ID)
	if instance {
		t.Setenv("BASHY_SESSION_CLAIM", "sha256:competing-session")
		if out, code := runSprint(t, "accept", "1", it.ID, "--no-rating"); code == 0 || !strings.Contains(out, "claude-11111111") || !strings.Contains(out, "current manager planner") {
			t.Fatalf("competing session exit %d: %s", code, out)
		}
		t.Setenv("BASHY_SESSION_CLAIM", "sha256:planner-session")
		t.Setenv("BASHY_SPRINT_ENFORCE", "must")
	}
	run("accept", "1", it.ID, "--no-rating")
	run("accept", "1", other.ID, "--no-rating")
	gitIdent(t, root)
	gitRun(t, root, "add", "docs/todo")
	gitRun(t, root, "commit", "-qm", "record review")
	run("end", "1", "--no-scorecard")
	posts, err := bus.Posts()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range posts {
		if p.To == "planner" && strings.Contains(p.Body, "sprint #1 ended") {
			t.Fatal("redundant reviewer wake", p)
		}
	}
}

func TestSprintWaitThread(t *testing.T) {
	scorecardEndFixture(t)
	dir, _ := sprintStoreDir()
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := findWeaveStory(q, 1)
	weaveStoryAppend(s, "worker", "comment", "took conductor lease (was unclaimed)")
	weaveStoryAppend(s, "Ada", kindStage, "took conductor lease (was unclaimed)")
	weaveStoryAppend(s, "Ada", kindStage, "stopped; lifecycle ended (doing → done), conductor lease released")
	weaveStoryAppend(s, "worker", kindStage, "handoff to reviewer: took conductor lease")
	weaveStoryAppendEntry(s, weaveComment{Author: "worker", Kind: kindSubmit, StoryID: "abc", Body: "evidence"})
	if err := saveWeaveQueue(dir, q); err != nil {
		t.Fatal(err)
	}
	for event, want := range map[string]string{"taken": "Ada", "handback": "reviewer", "submitted": "abc", "done": "lifecycle ended"} {
		out, code := runSprint(t, "wait", "1", "--for", event, "--since", "1h", "--json", "--timeout", "100ms")
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("%s exit %d: %.180s", event, code, out)
		}
	}
	if out, code := runSprint(t, "wait", "1", "--for", "submitted", "--timeout", "10ms"); code == 0 || !strings.Contains(out, "doing") {
		t.Errorf("stale exit %d: %.180s", code, out)
	}
}

// Record a reviewer's approving verdict, from another vendor than the
// fixtures' workers, without moving the manager lease. Only a test whose
// sprint requires a review needs it.
func approveFixtureStory(t *testing.T, story string) {
	t.Helper()
	old := os.Getenv("WEAVE_CONDUCTOR")
	t.Setenv("WEAVE_CONDUCTOR", "review-b")
	defer t.Setenv("WEAVE_CONDUCTOR", old)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "review-b", Tool: "codex", Model: "gpt-5.5"}); err != nil {
		t.Fatal(err)
	}
	if out, code := runSprint(t, "review-result", "1", "--story", story, "--verdict", "approve"); code != 0 {
		t.Fatal(out)
	}
}

// requireFixtureReview turns the opt-in review check on for sprint 1.
func requireFixtureReview(t *testing.T, f *sprintLinkStoryFixture) {
	t.Helper()
	if _, stderr, err := f.run(t, "directive", "add", "1", "reviews on this sprint", "--by", "operator", "--id", "reviews", "--preapprove", "require:review"); err != nil {
		t.Fatal(stderr)
	}
}

// By default accept needs no review and says nothing about one. A sprint
// turns the check on with a require:review directive and off by removing it.
func TestSprintAcceptReviewIsOptIn(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	second := addSprintStory(t, f, "second")
	third := addSprintStory(t, f, "third")
	for _, it := range []string{second.ID, third.ID} {
		if _, stderr, err := f.run(t, "claim", "1", it, "--repo", f.storyRoot, "--as", "worker"); err != nil {
			t.Fatalf("claim: %v %s", err, stderr)
		}
		if _, stderr, err := f.run(t, "submit", "1", it, "--repo", f.storyRoot, "--as", "worker", "-m", "tests green"); err != nil {
			t.Fatalf("submit: %v %s", err, stderr)
		}
	}
	out, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating")
	if err != nil || strings.Contains(out+stderr, "review") {
		t.Fatalf("default accept must close without a review and not mention one: %v %s %s", err, out, stderr)
	}
	if it := storyNow(t, f, f.story.ID); it.Status != todopkg.StatusDone {
		t.Fatalf("default accept left the story %q", it.Status)
	}

	requireFixtureReview(t, f)
	_, stderr, err = f.run(t, "accept", "1", second.ID, "--repo", f.storyRoot, "--no-rating")
	for _, want := range []string{"bashy sprint review 1 " + second.ID, "--preapprove no-review:" + shortSprintStoryID(second.ID), "bashy sprint directive rm 1 reviews"} {
		if err == nil || !strings.Contains(stderr, want) {
			t.Fatalf("accept with review required: want refusal naming %q, got %v %s", want, err, stderr)
		}
	}
	if it := storyNow(t, f, second.ID); it.Status != todopkg.StatusSubmitted {
		t.Fatalf("refused accept changed the story: %q", it.Status)
	}

	if _, stderr, err := f.run(t, "directive", "rm", "1", "reviews", "--by", "operator"); err != nil {
		t.Fatal(stderr)
	}
	if _, stderr, err := f.run(t, "accept", "1", second.ID, "--repo", f.storyRoot, "--no-rating"); err != nil {
		t.Fatalf("accept after the requirement was turned off: %v %s", err, stderr)
	}

	// A designated reviewer requires a review too, as it always did.
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		findWeaveStory(q, 1).Reviewer = "planner"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := f.run(t, "accept", "1", third.ID, "--repo", f.storyRoot, "--no-rating"); err == nil || !strings.Contains(stderr, "bashy sprint review 1 "+third.ID) || !strings.Contains(stderr, "no-review:*") {
		t.Fatalf("accept on a sprint with a reviewer: %v %s", err, stderr)
	}
}

// Where a review is required, the manager's --override --reason accepts one
// story without it, and the reason is on the card.
func TestSprintAcceptOverridePassesRequiredReview(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	requireFixtureReview(t, f)
	_, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating")
	if err == nil || !strings.Contains(stderr, "bashy sprint accept 1 "+f.story.ID+" --override --reason") {
		t.Fatalf("refusal must name the override: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating", "--override", "--reason", "reviewed in person"); err != nil {
		t.Fatalf("accept with override: %v %s", err, stderr)
	}
	if it := storyNow(t, f, f.story.ID); it.Status != todopkg.StatusDone {
		t.Fatalf("overridden accept left the story %q", it.Status)
	}
	noted, audited := false, false
	for _, c := range f.sprint(t).Thread {
		if strings.Contains(c.Body, " accepted story "+shortSprintStoryID(f.story.ID)) && strings.Contains(c.Body, "required review overridden: reviewed in person") {
			noted = true
		}
		if c.Kind == "override" && strings.Contains(c.Body, "reviewed in person") {
			audited = true
		}
	}
	if !noted || !audited {
		t.Fatalf("override reason not recorded on the card: acceptance=%v audit=%v", noted, audited)
	}
}

func TestSprintIndependentApproval(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	requireFixtureReview(t, f)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "peer", Tool: "claude", Model: "opus4.8"}); err != nil {
		t.Fatal(err)
	}
	refuse := func() {
		t.Helper()
		_, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating")
		if err == nil || !strings.Contains(stderr, "bashy sprint review 1 "+f.story.ID+" --author claude:opus5 --author-band ") || !strings.Contains(stderr, "--exclude-tool claude") {
			t.Fatalf("refusal: %v %s", err, stderr)
		}
	}
	refuse()
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err != nil {
		t.Fatal(stderr)
	}
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	refuse()
	approveFixtureStory(t, f.story.ID)
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating"); err != nil {
		t.Fatal(stderr)
	}
	if s := f.sprint(t); s.Reviewer != "" || s.Lease.Holder != "manager" || !sprintAcceptanceEvidence(s, f.story.ID) {
		t.Fatal("acceptance changed the seat or lost the decision")
	}
}

// The owner may waive the independent review for a story whose outcome is a
// fact, by a directive on the card. Nothing short of an explicit rule naming
// the story (or every story) waives it, and the acceptance names the waiver.
func TestSprintOwnerWaivesReview(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	accept := func() (string, error) {
		t.Helper()
		_, stderr, err := f.run(t, "accept", "1", f.story.ID, "--repo", f.storyRoot, "--no-rating")
		return stderr, err
	}
	directive := func(text, rule string) {
		t.Helper()
		if _, stderr, err := f.run(t, "directive", "add", "1", text, "--by", "operator", "--preapprove", rule); err != nil {
			t.Fatal(stderr)
		}
	}
	directive("reviews on this sprint", "require:review")
	stderr, err := accept()
	if err == nil || !strings.Contains(stderr, "bashy sprint directive add 1 ") || !strings.Contains(stderr, "--preapprove no-review:"+shortSprintStoryID(f.story.ID)) {
		t.Fatalf("refusal must name the waiver command: %v %s", err, stderr)
	}
	// A blanket pre-approval, another action and another story waive nothing.
	directive("everything deferred work may do", "*")
	directive("defer low priorities", "defer:p2,p3")
	directive("no review for some other story", "no-review:0000aaaa")
	if _, err := accept(); err == nil {
		t.Fatal("accepted without a review and without a waiver for this story")
	}
	if sprintAcceptanceEvidence(f.sprint(t), f.story.ID) {
		t.Fatal("a refused acceptance was recorded")
	}
	directive("outcome is a test result: pass or fail", "no-review:"+shortSprintStoryID(f.story.ID))
	if stderr, err := accept(); err != nil {
		t.Fatal(stderr)
	}
	s := f.sprint(t)
	if !sprintAcceptanceEvidence(s, f.story.ID) {
		t.Fatal("the acceptance was not recorded")
	}
	last := s.Thread[len(s.Thread)-1]
	found := false
	for _, c := range s.Thread {
		if strings.Contains(c.Body, " accepted story "+shortSprintStoryID(f.story.ID)) {
			last, found = c, true
		}
	}
	if !found || !strings.Contains(last.Body, "review waived by operator") || !strings.Contains(last.Body, "outcome is a test result: pass or fail") {
		t.Fatalf("the acceptance does not name the waiver: %q", last.Body)
	}
}

// The manager holds a real token; the story is linked to one run.
func runReviewFixture(t *testing.T, manager string) *sprintLinkStoryFixture {
	t.Helper()
	f := newSprintLinkStoryFixture(t, false)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "review-b", Tool: "codex", Model: "gpt-5.5"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEAVE_CONDUCTOR", manager)
	t.Setenv(sprintLeaseTokenEnv, "fixture-token")
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.Owner = manager
		s.Lease.Holder = manager
		s.Lease.TokenHash = sprintLeaseTokenHash("fixture-token")
		s.Runs = []sprintRun{{Repo: "fixture", ID: 2, Story: f.story.ID}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

// lastReviewEntry is the newest verdict on the fixture's sprint thread.
func lastReviewEntry(t *testing.T, f *sprintLinkStoryFixture) weaveComment {
	t.Helper()
	s := f.sprint(t)
	for i := len(s.Thread) - 1; i >= 0; i-- {
		if s.Thread[i].Kind == "review" {
			return s.Thread[i]
		}
	}
	t.Fatal("no verdict on the sprint thread")
	return weaveComment{}
}

// One manager check: a caller presenting the lease token is the manager,
// whatever name its session carries. Without the token the session must be
// the one the lease names.
func TestSprintManagerIsWhoeverHoldsTheLeaseToken(t *testing.T) {
	f := runReviewFixture(t, "worker")
	t.Setenv("WEAVE_CONDUCTOR", "another-session")
	if err := requireSprintManager(f.sprint(t)); err != nil {
		t.Fatalf("token holder refused: %v", err)
	}
	t.Setenv(sprintLeaseTokenEnv, "")
	if err := requireSprintManager(f.sprint(t)); err == nil || !strings.Contains(err.Error(), "current manager worker") || !strings.Contains(err.Error(), "bashy sprint take 1 --owner") {
		t.Fatalf("caller with neither the token nor the seat: %v", err)
	}
}

// A verdict is a record: review-result needs no live session and no proof of
// who is calling. It writes the caller's name and that name's vendor.
func TestSprintReviewResultRecordsWithoutLiveSession(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "review-b", Tool: "codex", Model: "gpt-5.5"}); err != nil {
		t.Fatal(err)
	}
	last := func() weaveComment {
		t.Helper()
		return lastReviewEntry(t, f)
	}
	t.Setenv("WEAVE_CONDUCTOR", "review-b")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err != nil {
		t.Fatalf("verdict with no live session: %v %s", err, stderr)
	}
	if c := last(); c.Kind != "review" || c.Author != "review-b" || c.StoryID != f.story.ID || c.Review == nil || c.Review.Verdict != "approve" || c.Review.Vendor != "codex" {
		t.Fatalf("recorded verdict = %+v review=%+v", c, c.Review)
	}
	// The name can be given; a name the catalog does not know records no vendor.
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--reviewer", "a-person", "--verdict", "request-changes"); err != nil {
		t.Fatalf("named reviewer: %v %s", err, stderr)
	}
	if c := last(); c.Author != "a-person" || c.Review == nil || c.Review.Verdict != "request-changes" || c.Review.Vendor != "" {
		t.Fatalf("named verdict = %+v review=%+v", c, c.Review)
	}
	// With no review required, the author's own note is recorded too.
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--reviewer", "worker", "--verdict", "approve"); err != nil {
		t.Fatalf("author verdict with no review required: %v %s", err, stderr)
	}
	// Where the sprint requires a review, the author cannot approve their own
	// story, and the refusal names the review command and the way out.
	requireFixtureReview(t, f)
	_, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--reviewer", "worker", "--verdict", "approve")
	if err == nil || !strings.Contains(stderr, "own story") || !strings.Contains(stderr, "bashy sprint review 1 "+f.story.ID) || !strings.Contains(stderr, "bashy sprint directive rm 1 reviews") {
		t.Fatalf("author verdict with a review required: %v %s", err, stderr)
	}
}

// With a review required, a run verdict counts only from another name than
// the author, and nothing is persisted for a refused one.
func TestSprintRunVerdictNeedsAnotherNameThanTheAuthor(t *testing.T) {
	f := runReviewFixture(t, "worker")
	requireFixtureReview(t, f)
	if _, _, err := f.run(t, "review-result", "1", "--run", "fixture#2", "--reviewer", "worker", "--verdict", "approve"); err == nil {
		t.Fatal("author approved own run")
	}
	if records, err := sprintPlantedRead(1); err != nil || len(records.Records) != 0 {
		t.Fatal("refusal persisted a verdict", err)
	}
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err == nil || !strings.Contains(stderr, "bashy sprint review") {
		t.Fatalf("accept: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "review-result", "1", "--run", "fixture#2", "--reviewer", "review-b", "--verdict", "approve"); err != nil {
		t.Fatalf("run verdict: %v %s", err, stderr)
	}
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err != nil {
		t.Fatalf("accept after another vendor approved: %v %s", err, stderr)
	}
}

func TestSprintReviewCommentCannotReplayRunVerdict(t *testing.T) {
	f := runReviewFixture(t, "review-b")
	requireFixtureReview(t, f)
	run := func(args ...string) {
		t.Helper()
		if _, stderr, err := f.run(t, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, stderr)
		}
	}
	run("review-result", "1", "--run", "fixture#2", "--reviewer", "review-b", "--verdict", "approve")
	s := f.sprint(t)
	if err := requireSprintReviewer(s, f.story.ID, "worker", ""); err != nil {
		t.Fatal(err)
	}
	body := s.Thread[len(s.Thread)-1].Body
	s.Runs[0].Story = "another"
	if requireSprintReviewer(s, f.story.ID, "worker", "") == nil {
		t.Fatal("approval followed a different story")
	}
	run("submit", "1", f.story.ID, "--as", "worker", "-m", "another delivery")
	run("comment", "1", "--kind", "review", "--author", "review-b", "-m", body)
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err == nil || !strings.Contains(stderr, "bashy sprint review") {
		t.Fatalf("replay: %v %s", err, stderr)
	}
}

func TestSprintApprovalFreezesVendorAndCanonicalizesRemoteTool(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	cat := fleetCatalog()
	if err := cat.SaveTool(fleet.Tool{Name: "review-tool", Aliases: []string{"review-alias"}}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "peer", Tool: "review-tool", Model: "opus5"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err != nil {
		t.Fatal(stderr)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "peer", Tool: "claude", Model: "opus5"}); err != nil {
		t.Fatal(err)
	}
	s := f.sprint(t)
	if err := requireSprintReviewer(s, f.story.ID, "worker", ""); err != nil {
		t.Fatal("reviewer rebind changed verdict", err)
	}
	for _, binding := range []string{"review-alias:other", "unregistered:other"} {
		if requireSprintReviewer(s, f.story.ID, "remote", binding) == nil {
			t.Fatalf("accepted %s", binding)
		}
	}
}

// This helper runs as the CLI child of a real weave wrapper.
func TestSprintReviewerProcess(t *testing.T) {
	story := os.Getenv("TEST_REVIEW_STORY")
	if story == "" {
		return
	}
	// TestMain clears store overrides. Restore only the isolated fixture
	// directories. The reviewer identity comes from the actual launch.
	for _, key := range []string{"BASHY_SPRINT_DIR", "BASHY_ROOM_DIR", "BASHY_FLEET_DIR", fleet.InstanceDirEnv} {
		t.Setenv(key, os.Getenv("TEST_REVIEW_"+key))
	}
	out, code := runSprint(t, "review-result", "1", "--story", story, "--verdict", "approve")
	if code != 0 {
		t.Fatal(out)
	}
}

func TestSprintReviewerWeaveLaunch(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	root := setupIsolationFixture(t)
	cat := fleetCatalog()
	t.Setenv("BASHY_FLEET_DIR", cat.Root())
	t.Setenv(fleet.InstanceDirEnv, t.TempDir())
	t.Setenv("TEST_REVIEW_STORY", f.story.ID)
	for _, key := range []string{"BASHY_SPRINT_DIR", "BASHY_ROOM_DIR", "BASHY_FLEET_DIR", fleet.InstanceDirEnv} {
		t.Setenv("TEST_REVIEW_"+key, os.Getenv(key))
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		cat.SaveTool(fleet.Tool{Name: "review-cli", Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: exe, Launch: fleet.ToolLaunch{Exec: exe + " -test.run=^TestSprintReviewerProcess$ -- --model {model} {prompt}"}}}),
		cat.SaveModel(fleet.Model{Name: "review-model", Band: 3, CostMicro: 100}),
		cat.SaveAgent(fleet.Agent{Name: "stand-in", Tool: "review-cli", Model: "review-model"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	cmd := newSprintReviewCmd()
	cmd.SetContext(t.Context())
	if err = launchSprintReview(cmd, 1, root, sprintAssignEvent{Story: f.story.ID, Agent: "stand-in"}); err != nil {
		t.Fatal(err)
	}
	// The verdict of a reviewer run is recorded under the agent that
	// `sprint review` scheduled, with that agent's vendor.
	if c := lastReviewEntry(t, f); c.Author != "stand-in" || c.StoryID != f.story.ID || c.Review == nil || c.Review.Verdict != "approve" || c.Review.Vendor != "review-cli" {
		t.Fatalf("reviewer run verdict = %+v review=%+v", c, c.Review)
	}
	requireFixtureReview(t, f)
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err != nil {
		t.Fatal(stderr)
	}
	if s := f.sprint(t); s.Lease.Holder != "manager" || !sprintAcceptanceEvidence(s, f.story.ID) {
		t.Fatal("manager did not accept")
	}
}

// The review rule must reach an agent from the commands it runs.
func TestReviewRuleIsNamedWhereAManagerIsHandedASprint(t *testing.T) {
	if !strings.Contains(newSprintSuperviseCmd().Long, "bashy supervisor") || !strings.Contains(newWeaveStoryHandoffCmd().Long, "bashy supervisor") {
		t.Fatal("help does not name the review rule")
	}
	scorecardEndFixture(t)
	out, _ := runSprint(t, "handoff", "1", "--to", "planner", "-m", "ready")
	if !strings.Contains(out, "no reviewed terms") || !strings.Contains(out, "bashy supervisor") {
		t.Fatalf("handoff without reviewed terms gave no pointer: %s", out)
	}
	// No manager named, no pointer: a plain pause is not a handoff of work.
	if out, _ := runSprint(t, "handoff", "1", "-m", "stepping away"); strings.Contains(out, "no reviewed terms") {
		t.Fatalf("plain pause printed the pointer: %s", out)
	}
}
