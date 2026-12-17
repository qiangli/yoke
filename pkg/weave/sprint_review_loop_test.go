package weave

import (
	"fmt"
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
	if err := room.Join(room.Card{ID: "session-b", Nick: "session-b", PID: os.Getpid(), Mode: "interactive", Caps: []string{"steer-inbox:fake-inbox"}}); err != nil {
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
	check("fake-inbox", "implement the plan")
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
	joinReviewSession(t, "builder")
	if out, code := runSprint(t, "review-result", "1", "--story", it.ID, "--verdict", "approve"); code == 0 || !strings.Contains(out, "own story") {
		t.Fatalf("self review: %s", out)
	}
	room.Leave(room.AgentClaimID("builder"))
	seedLiveAgent(t, "builder")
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

// Record an actual reviewer verdict without moving the manager lease.
func approveFixtureStory(t *testing.T, story string) {
	t.Helper()
	old := os.Getenv("WEAVE_CONDUCTOR")
	t.Setenv("WEAVE_CONDUCTOR", "review-b")
	defer t.Setenv("WEAVE_CONDUCTOR", old)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "review-b", Tool: "codex", Model: "gpt-5.5"}); err != nil {
		t.Fatal(err)
	}
	joinReviewSession(t, "review-b")
	if out, code := runSprint(t, "review-result", "1", "--story", story, "--verdict", "approve"); code != 0 {
		t.Fatal(out)
	}
}

func TestSprintIndependentApproval(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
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
	joinReviewSession(t, "peer")
	t.Setenv("WEAVE_CONDUCTOR", "peer")
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err != nil {
		t.Fatal(stderr)
	}
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	refuse()
	room.Leave(room.AgentClaimID("peer"))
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

func joinReviewSession(t *testing.T, name string) {
	t.Helper()
	agent, tool, _, err := fleetCatalog().Binding(name)
	if err != nil {
		t.Fatal(err)
	}
	id := room.AgentClaimID(name)
	if err := room.Join(room.Card{ID: id, Nick: name, Tool: tool.Name, Model: agent.Model, PID: os.Getpid(), Mode: "interactive", Caps: []string{room.CapInboxDelivery}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { room.Leave(id) })
}

// The manager has a real token and an existing session. A different name
// supplied on the command line must never become the author of a verdict.
func runReviewFixture(t *testing.T, manager string) *sprintLinkStoryFixture {
	t.Helper()
	f := newSprintLinkStoryFixture(t, false)
	if err := fleetCatalog().SaveAgent(fleet.Agent{Name: "review-b", Tool: "codex", Model: "gpt-5.5"}); err != nil {
		t.Fatal(err)
	}
	joinReviewSession(t, manager)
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

func TestSprintRunReviewerCannotBeSuppliedByManager(t *testing.T) {
	f := runReviewFixture(t, "worker")
	if _, _, err := f.run(t, "review-result", "1", "--run", "fixture#2", "--reviewer", "review-b", "--verdict", "approve"); err == nil {
		t.Fatal("manager signed as another reviewer")
	}
	if _, _, err := f.run(t, "review-result", "1", "--run", "fixture#2", "--reviewer", "worker", "--verdict", "approve"); err == nil {
		t.Fatal("author approved own run")
	}
	if records, err := sprintPlantedRead(1); err != nil || len(records.Records) != 0 {
		t.Fatal("refusal persisted a verdict", err)
	}
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err == nil || !strings.Contains(stderr, "bashy sprint review") {
		t.Fatalf("accept: %v %s", err, stderr)
	}
}

func TestSprintReviewCommentCannotReplayRunVerdict(t *testing.T) {
	f := runReviewFixture(t, "review-b")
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

func TestSprintStoryVerdictRequiresReviewerSession(t *testing.T) {
	f := runReviewFixture(t, "worker")
	room.Leave(room.AgentClaimID("worker"))
	t.Setenv("WEAVE_CONDUCTOR", "review-b")
	refuse := func() {
		t.Helper()
		if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err == nil || !strings.Contains(stderr, "verified live session") {
			t.Fatalf("forged reviewer: %v %s", err, stderr)
		}
	}
	refuse()
	id := room.AgentClaimID("review-b")
	if err := room.Join(room.Card{ID: id, Nick: "review-b", PID: os.Getpid(), SessionClaim: bus.HashSessionClaim("other-session")}); err != nil {
		t.Fatal(err)
	}
	prev := bus.CurrentSessionClaim
	bus.CurrentSessionClaim = func(string) string { return "authors-session" }
	t.Cleanup(func() { bus.CurrentSessionClaim = prev; room.Leave(id) })
	refuse()
	if err := requireSprintReviewer(f.sprint(t), f.story.ID, "worker", ""); err == nil {
		t.Fatal("forged story approval counted")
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
	joinReviewSession(t, "peer")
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

func TestSprintReviewerWatcherCannotSelfSeat(t *testing.T) {
	f := runReviewFixture(t, "worker")
	room.Leave(room.AgentClaimID("worker"))
	t.Setenv("WEAVE_CONDUCTOR", "review-b")
	id := room.AgentClaimID("review-b")
	prev := bus.CurrentSessionClaim
	bus.CurrentSessionClaim = func(string) string { return "chosen" }
	t.Cleanup(func() { bus.CurrentSessionClaim = prev; room.Leave(id) })
	if err := room.Join(room.Card{ID: id, Nick: "review-b", Tool: "codex", Mode: "inbox", PID: os.Getpid(), OwnerPID: os.Getpid(), SessionClaim: bus.HashSessionClaim("chosen")}); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve")
	if err == nil || !strings.Contains(stderr, "bashy sprint review 1 "+f.story.ID) || strings.Contains(stderr, "inbox") {
		t.Fatalf("%v %s", err, stderr)
	}
	if requireSprintReviewer(f.sprint(t), f.story.ID, "worker", "") == nil {
		t.Fatal("watcher approval counted")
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
	if _, stderr, err := f.run(t, "accept", "1", f.story.ID, "--no-rating"); err != nil {
		t.Fatal(stderr)
	}
	if s := f.sprint(t); s.Lease.Holder != "manager" || !sprintAcceptanceEvidence(s, f.story.ID) {
		t.Fatal("manager did not accept")
	}
}

func TestSprintReviewerUnassignedInstance(t *testing.T) {
	f := runReviewFixture(t, "worker")
	it, l := instanceRun(t)
	l.Nick, l.Tool, l.ToolName, l.ModelName = "codex:gpt-5.5", "codex", "codex", "gpt-5.5"
	if _, err := weaveOpenRunInstance(it, l, "review"); err != nil || it.Instance == "" {
		t.Fatalf("open reviewer: %v", err)
	}
	defer weaveRetireRunInstance(it)
	for _, kv := range weaveInstanceEnv(nil, it) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	id := fmt.Sprintf("weave-%d-%d", it.ID, os.Getpid())
	if err := room.Join(room.Card{ID: id, Mode: "weave", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	defer room.Leave(id)
	if err := sprintAssignRecord(newSprintReviewCmd(), 1, "review-assign", sprintAssignEvent{Story: "another", Agent: "review-b", Instance: it.Instance, Run: it.ID}); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := f.run(t, "review-result", "1", "--story", f.story.ID, "--verdict", "approve"); err == nil || !strings.Contains(stderr, "bashy sprint review 1 "+f.story.ID) {
		t.Fatalf("%v %s", err, stderr)
	}
	if requireSprintReviewer(f.sprint(t), f.story.ID, "worker", "") == nil {
		t.Fatal("unassigned approval counted")
	}
}
