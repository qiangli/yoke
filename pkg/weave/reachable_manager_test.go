package weave

import (
	"os"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
)

func TestReachableManager(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home+"/.bashy")
	t.Setenv("BASHY_SPRINT_DIR", t.TempDir())
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	seedAgent(t, "manager")
	if err := fleet.New().SaveAgent(fleet.Agent{Name: "worker", Aliases: []string{"Fern"}, Tool: "claude", Model: "fable5"}); err != nil {
		t.Fatal(err)
	}
	must := func(args ...string) {
		t.Helper()
		if out, code := runSprint(t, args...); code != 0 {
			t.Fatalf("%v: %s", args, out)
		}
	}
	must("add", "reachable")
	must("take", "1", "--owner", "manager")
	if err := room.Join(room.Card{ID: "oneshot-123", Nick: "worker", Member: "worker", Mode: "oneshot", PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	before := sprintOwnerSnapshotT(t, 1)
	for _, args := range [][]string{
		{"take", "1", "--owner", "worker", "--force"},
		{"start", "1", "--owner", "worker", "--for", "1h"},
		{"handoff", "1", "--to", "worker", "-m", "brief"},
		{"handoff", "1", "--to", "Fern", "-m", "brief"},
		{"handoff", "1", "--to", "member:worker", "--reviewer", "manager", "-m", "brief"},
	} {
		if out, code := runSprint(t, args...); code == 0 || !strings.Contains(out, "bashy chat -i --agent worker") {
			t.Errorf("%v: code %d %s", args, code, out)
		}
		if !sameSprintManager(before, sprintOwnerSnapshotT(t, 1)) {
			t.Fatal("changed manager on refusal")
		}
	}
	publishManagedSprintOwner(t, "worker")
	must("take", "1", "--owner", "worker", "--force")
}

func TestReachableManagerWorkerClaim(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	if err := room.Join(room.Card{ID: "oneshot-1", Member: "agent-a", Mode: "oneshot", PID: os.Getpid(), HarnessPID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	story := addSprintStory(t, f, "worker")
	if _, stderr, err := f.run(t, "claim", "1", story.ID, "--repo", f.storyRoot, "--as", "agent-a"); err != nil {
		t.Fatalf("worker claim: %v %s", err, stderr)
	}
	if got := storyNow(t, f, story.ID).Assignee; got != "agent-a" {
		t.Fatalf("worker = %q", got)
	}
}
