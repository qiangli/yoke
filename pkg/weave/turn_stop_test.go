package weave

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/room"
)

func TestStoppedTurnSprint(t *testing.T) {
	t.Setenv("BASHY_ROOM_DIR", t.TempDir())
	c := room.Card{ID: "worker", PID: os.Getpid(), Joined: time.Now().UTC().Format(time.RFC3339Nano)}
	if err := room.Join(c); err != nil {
		t.Fatal(err)
	}
	s := &weaveStory{ID: 970, Column: "doing", Lease: &weaveStoryLease{Holder: c.ID}, Reviewer: "reader", Execution: sprintExecution{CurrentFocus: &sprintStoryRef{ID: "sample"}}}
	b := turnBrief([]*weaveStory{s}, c)
	if b.Supervisor != "reader" || b.Story != "sample" || b.Sprint != 970 {
		t.Fatal(b)
	}
	claim := &coord.Claim{Kind: storyKind, Resource: "970/assigned"}
	claim.Holder.Name = "other"
	worker := turnBrief([]*weaveStory{s}, room.Card{ID: "other"}, claim)
	if worker.Story != "assigned" || worker.Supervisor != c.ID {
		t.Fatal(worker)
	}
	for _, state := range []string{"limit", "error", "terminal", ""} {
		var stop *room.TurnStop
		if state != "" {
			stop = &room.TurnStop{State: state, Reason: "test", Since: time.Now()}
		}
		if err := room.SetTurn(c, stop); err != nil {
			t.Fatal(err)
		}
		out := weaveStoryLeaseStatus(s, false, time.Now())
		if stop != nil && !strings.Contains(out, "stopped ("+state+")") || stop == nil && out != "fresh" {
			t.Fatal(state, out)
		}
	}
}
