package weave

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/policy/coord"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// Sprint 938, story 561e6c2d: a story shows as being worked from the first
// act that names it, a resource claim taken with --story.

func threadHas(t *testing.T, f *sprintLinkStoryFixture, want string) bool {
	t.Helper()
	out, _, err := f.run(t, "show", "1")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(out, want)
}

// The manager holding the lease takes a gate lane for a todo story: the story
// is claimed for it, through the real `bashy claim` command, and the thread
// says the resource claim caused it.
func TestResourceClaimWithStoryClaimsTodoStoryForLeaseHolder(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_COORD_DIR", filepath.Join(f.home, "coord"))
	for _, k := range []string{"BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_INSTANCE_UUID", "BASHY_INSTANCE_LABEL"} {
		t.Setenv(k, "")
	}
	t.Setenv("BASHY_AGENT", "manager")
	story := addSprintStory(t, f, "gate work")
	cmd := coord.NewClaimCmd(func() []string { return []string{f.storyRoot} })
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--kind", "path", filepath.Join(f.home, "lane-1"), "--story", "1/" + story.ID})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("resource claim: %v\n%s", err, out.String())
	}
	if it := storyNow(t, f, story.ID); it.Status != todopkg.StatusAssigned || it.Assignee != "manager" {
		t.Fatalf("story after the resource claim: %q %q, want assigned to manager\n%s", it.Status, it.Assignee, out.String())
	}
	if !strings.Contains(out.String(), "claimed "+shortSprintStoryID(story.ID)) {
		t.Fatalf("the caller was not told the story was claimed:\n%s", out.String())
	}
	if !threadHas(t, f, "claimed by the resource claim") || !threadHas(t, f, "--story 1/"+story.ID) {
		t.Fatal("the thread does not say the resource claim caused the story claim")
	}
}

// The story's assignee (a ready story assigned but not yet moved) is the
// other caller allowed.
func TestResourceClaimWithStoryClaimsForAssignee(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	story := addSprintStory(t, f, "assigned work")
	st := todopkg.RepoStore(f.storyRoot)
	it := storyNow(t, f, story.ID)
	it.Assignee = "agent-a"
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	if line := claimStoryForResource("1/"+story.ID, "agent-a", "lane-2"); !strings.Contains(line, "claimed") {
		t.Fatalf("assignee's resource claim: line %q", line)
	}
	if it := storyNow(t, f, story.ID); it.Status != todopkg.StatusAssigned || it.Assignee != "agent-a" {
		t.Fatalf("story: %q %q, want assigned to agent-a", it.Status, it.Assignee)
	}
}

// Every refusal case on the story keeps working: a story another agent holds
// is not taken over; a caller with no lease and no assignment changes
// nothing; a story that is not todo or ready is untouched; a sprint that is
// not running is untouched.
func TestResourceClaimWithStoryChangesNothingOutsideItsCase(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	held := addSprintStory(t, f, "held by another")
	st := todopkg.RepoStore(f.storyRoot)
	it := storyNow(t, f, held.ID)
	it.Assignee = "agent-a"
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	if line := claimStoryForResource("1/"+held.ID, "manager", "lane-3"); line != "" {
		t.Fatalf("lease holder took over a story agent-a holds: %q", line)
	}
	if it := storyNow(t, f, held.ID); it.Assignee != "agent-a" || it.Status != todopkg.StatusTodo {
		t.Fatalf("held story changed: %q %q", it.Status, it.Assignee)
	}

	free := addSprintStory(t, f, "free")
	if line := claimStoryForResource("1/"+free.ID, "stranger", "lane-4"); line != "" {
		t.Fatalf("a caller with no lease and no assignment claimed the story: %q", line)
	}
	if it := storyNow(t, f, free.ID); it.Assignee != "" || it.Status != todopkg.StatusTodo {
		t.Fatalf("free story changed: %q %q", it.Status, it.Assignee)
	}

	// The fixture's own story is already assigned to worker and in progress.
	if line := claimStoryForResource("1/"+f.story.ID, "worker", "lane-5"); line != "" {
		t.Fatalf("an assigned story was claimed again: %q", line)
	}

	// A sprint that is not running: the lease holder's claim leaves it.
	if err := withWeaveQueueLock(f.board, func(q *weaveQueue) error {
		findWeaveStory(q, 1).Column = "backlog"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if line := claimStoryForResource("1/"+free.ID, "manager", "lane-6"); line != "" {
		t.Fatalf("a story of a sprint that is not running was claimed: %q", line)
	}
	if it := storyNow(t, f, free.ID); it.Assignee != "" {
		t.Fatalf("stopped sprint's story changed: %q", it.Assignee)
	}
}
