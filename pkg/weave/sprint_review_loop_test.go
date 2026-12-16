package weave

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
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
	markStoryReady(it) // Sprint 908: dispatch takes only a ready story
	if _, err = store.Save(it); err != nil {
		t.Fatal(err)
	}
	other, err := todopkg.Add(store, "other", "", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	other.Sprint = 1
	markStoryReady(other) // Sprint 908: dispatch takes only a ready story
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
	check("planner", "sprint accept 1")
	for _, args := range [][]string{{"accept", "1", it.ID, "--no-rating"}, {"end", "1", "--no-scorecard"}} {
		if out, code := runSprint(t, args...); code == 0 || !strings.Contains(out, "planner") || !strings.Contains(out, "handoff") {
			t.Fatalf("%v: %s", args, out)
		}
	}
	run("handoff", "1", "--to", "planner", "-m", "ready for review")
	check("planner", "ready for review")
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	if instance {
		t.Setenv("WEAVE_CONDUCTOR", "")
		t.Setenv("BASHY_AGENT_ID", "claude-11111111")
		t.Setenv("BASHY_AGENT", "")
		t.Setenv("BASHY_INSTANCE_UUID", "11111111-2222-5333-8444-555555555555")
		t.Setenv("BASHY_SESSION_CLAIM", "sha256:planner-session")
	}
	run("take", "1", "--owner", "planner")
	if instance {
		t.Setenv("BASHY_SESSION_CLAIM", "sha256:competing-session")
		if out, code := runSprint(t, "accept", "1", it.ID, "--no-rating"); code == 0 || !strings.Contains(out, "claude-11111111") || !strings.Contains(out, "bashy sprint take 1 --owner planner") {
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
