package weave

import (
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
)

func TestSprintWaitBlocked(t *testing.T) {
	scorecardEndFixture(t)
	seedLiveAgent(t, "planner")
	// The blocker's author is the caller, so pin it: an ambient identity in
	// the host environment would otherwise leak into the thread.
	t.Setenv("BASHY_PRINCIPAL", "Ada")
	dir, _ := sprintStoreDir()
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.Reviewer = "planner"
		weaveStoryAppend(s, "worker", "decision", "worker yielded story abc12345 back to the queue")
		weaveStoryAppend(s, "worker", "note", "worker yielded story abc12345 back to the queue: quoted")
		weaveStoryAppend(s, "worker", "decision", "worker yielded story abc12345 back to the queue: needs guidance")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out, code := runSprint(t, "comment", "1", "--kind", "blocker", "-m", "gate unavailable"); code != 0 || strings.Contains(out, "NOT notified") {
		t.Fatal(out)
	}
	for _, tc := range []struct{ events, author, want string }{
		{"blocked", "Ada", "gate unavailable"},
		{"handback,submitted,blocked", "worker", "needs guidance"},
	} {
		out, code := runSprint(t, "wait", "1", "--for", tc.events, "--from", tc.author, "--since", "1h", "--json", "--timeout", "100ms")
		if code != 0 || !strings.Contains(out, tc.want) {
			t.Errorf("%s exit %d: %s", tc.events, code, out)
		}
	}
	if _, code := runSprint(t, "wait", "1", "--for", "blocked,bad", "--since", "1h", "--timeout", "100ms"); code == 0 {
		t.Error("accepted unknown event")
	}
	posts, err := bus.Posts()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range posts {
		if p.To == "planner" && strings.Contains(p.Body, "gate unavailable") {
			return
		}
	}
	t.Error("reserved reviewer was not notified of the blocker")
}

func TestSprintWaitStalled(t *testing.T) {
	scorecardEndFixture(t)
	dir, _ := sprintStoreDir()
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		weaveStoryAppend(s, "worker", "note", "stalled")
		weaveStoryAppend(s, "steward", "stalled", "session-a")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out, code := runSprint(t, "wait", "1", "--for", "handback,stalled", "--since", "1h", "--timeout", "100ms"); code != 0 || !strings.Contains(out, "session-a") {
		t.Fatalf("exit %d: %s", code, out)
	}
}
