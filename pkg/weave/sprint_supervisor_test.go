package weave

import (
	"context"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/room"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestSupervisorInstructionsOnScorecard(t *testing.T) {
	home := scorecardEndFixture(t)
	publishManagedSprintOwner(t, "Ada")
	withSprintOwnerLauncher(t, func(context.Context, SprintOwnerRequest) (SprintOwnerSession, error) {
		return SprintOwnerSession{ID: "session", Reused: true, Transport: room.TransportManaged}, nil
	})
	for _, body := range []string{"fix the retry algorithm", "release the umbrella claim", "submit the waiting line", "move the hosted test to the gate host"} {
		args := []string{"instruct", "1", "--instruction", body}
		if body != "fix the retry algorithm" {
			args = append(args, "--coordination")
		}
		if out, code := runSprint(t, args...); code != 0 {
			t.Errorf("instruct: %s", out)
		}
	}
	if got := scorecardThread(t, home, "instruct"); len(got) != 1 || got[0].Body != "fix the retry algorithm" {
		t.Errorf("work instructions: %v", got)
	}
	if got := scorecardThread(t, home, "coordination"); len(got) != 3 || got[0].Body != "release the umbrella claim" {
		t.Errorf("coordination: %v", got)
	}
	if out, code := runSprint(t, "end", "1"); code != 0 || !strings.Contains(out, "supervisor instructions: 1") {
		t.Errorf("end: %s", out)
	}
}

func TestSupervisorHoldingLeaseNeedsIndependentApproval(t *testing.T) {
	for _, reviewer := range []string{"", "someone-else", "planner"} {
		t.Run("reviewer="+reviewer, func(t *testing.T) {
			scorecardEndFixtureOwnedBy(t, "planner")
			t.Setenv("BASHY_PRINCIPAL", "")
			withSprintSupervisor(t, "planner", true)
			seedLiveAgent(t, "builder")
			root := mustStoryRoot(t)
			st := todopkg.RepoStore(root)
			it, err := todopkg.Add(st, "review", "", "p1", nil, "", "")
			if err != nil {
				t.Fatal(err)
			}
			it.Sprint = 1
			it.Assignee = "builder"
			if _, err = st.Save(it); err != nil {
				t.Fatal(err)
			}
			dir, _ := sprintStoreDir()
			if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
				s := findWeaveStory(q, 1)
				s.Reviewer = reviewer
				s.StoryRoots = []string{root}
				weaveStoryAppendEntry(s, weaveComment{Author: "builder", Kind: kindSubmit, StoryID: it.ID, Body: "targeted tests passed"})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			// A review is required only on a sprint with a designated reviewer
			// (or a require:review directive); without one accept just closes.
			var out string
			var code int
			if reviewer != "" {
				out, code = runSprint(t, "accept", "1", it.ID, "--no-rating")
				if code == 0 || !strings.Contains(out, "bashy sprint review") {
					t.Fatalf("unreviewed accept: %s", out)
				}
				approveFixtureStory(t, it.ID)
			}
			if out, code = runSprint(t, "accept", "1", it.ID, "--no-rating"); code != 0 {
				t.Fatal(out)
			}
			gitIdent(t, root)
			gitRun(t, root, "add", "docs/todo")
			gitRun(t, root, "commit", "-qm", "fixture")
			if out, code = runSprint(t, "handoff", "1", "-m", "release before end"); code != 0 {
				t.Fatal(out)
			}
			if out, code = runSprint(t, "end", "1", "--no-scorecard"); code == 0 || !strings.Contains(out, "bashy sprint take 1 --owner") {
				t.Fatalf("supervisor ended without a lease: %s", out)
			}
			if out, code = runSprint(t, "take", "1", "--owner", "planner"); code != 0 {
				t.Fatal(out)
			}
			t.Setenv(sprintLeaseTokenEnv, readSprintLeaseToken(1, "planner"))
			out, code = runSprint(t, "end", "1", "--no-scorecard")
			if code != 0 {
				t.Fatal(out)
			}
		})
	}
}

func TestSupervisorHandbackScoresManager(t *testing.T) {
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "builder", kindStage, "handoff to planner: delivery ready")
	weaveStoryAppend(s, "builder", kindStage, "handed off — released conductor lease")
	weaveStoryAppend(s, "planner", kindStage, "took conductor lease (was unclaimed)")
	if got := sprintManagerName(s); got != "builder" {
		t.Errorf("scored %s instead of builder", got)
	}
}

func TestSupervisorTakebackScoresManager(t *testing.T) {
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "planner", kindStage, "force-took conductor lease from builder")
	if got := sprintManagerName(s); got != "builder" {
		t.Errorf("scored %s instead of builder", got)
	}
}

func TestSupervisorStaleTakebackScoresManager(t *testing.T) {
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "planner", kindStage, "took STALE conductor lease from builder (recovery)")
	if got := sprintManagerName(s); got != "builder" {
		t.Errorf("scored %s instead of builder", got)
	}
}

func TestSupervisorTakebackPrefersLatestHolder(t *testing.T) {
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "builder", kindStage, "handoff to planner: delivery ready")
	weaveStoryAppend(s, "builder", kindStage, "handed off — released conductor lease")
	weaveStoryAppend(s, "planner", kindStage, "force-took conductor lease from helper")
	if got := sprintManagerName(s); got != "helper" {
		t.Errorf("scored %s instead of helper", got)
	}
}

func TestSupervisorRetiredTakebackScoresManager(t *testing.T) {
	// Real entry text from Sprint 933: the reviewer took the sprint back
	// from the delivery manager's retired pool seat.
	s := &weaveStory{Reviewer: "claude-fable5.2", Owner: "claude-fable5.2", Lease: &weaveStoryLease{Holder: "claude-fable5.2"}}
	weaveStoryAppend(s, "claude-fable5.2", kindStage, "renamed own conductor lease from pool-pxozozfbbr6xghlc")
	if got := sprintManagerName(s); got != "pool-pxozozfbbr6xghlc" {
		t.Errorf("scored %s instead of pool-pxozozfbbr6xghlc", got)
	}
}

func TestSupervisorSelfRenameScoresReviewer(t *testing.T) {
	// A true same-agent rename: the previous holder is the reviewer's own
	// earlier name, so the reviewer keeps the credit.
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "planner", kindStage, "renamed own conductor lease from PLANNER")
	if got := sprintManagerName(s); got != "planner" {
		t.Errorf("scored %s instead of planner", got)
	}
}

func TestSupervisorRecordedSeatAgentScoresAgent(t *testing.T) {
	// The seat is always released before a take-back, so its id resolves
	// to nothing at end time. The card recorded the agent behind it at
	// the pool handoff, and the scorecard credits that agent.
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "builder", kindStage, "handoff to pool-abc: delivery ready")
	weaveStoryAppend(s, "builder", kindStage, "pool seat pool-abc runs agent builder")
	weaveStoryAppend(s, "builder", kindStage, "handed off — released conductor lease")
	weaveStoryAppend(s, "planner", kindStage, "renamed own conductor lease from pool-abc")
	if got := sprintManagerName(s); got != "builder" {
		t.Fatalf("scored %s instead of builder", got)
	}
	cat := fleet.New(fleet.WithRoot(t.TempDir()), fleet.WithoutCloudOverlay())
	if err := cat.SaveAgent(fleet.Agent{Name: "builder", Tool: "muse", Model: "muse-spark1.3"}); err != nil {
		t.Fatal(err)
	}
	prev := fleetCatalog
	fleetCatalog = func() *fleet.Catalog { return cat }
	t.Cleanup(func() { fleetCatalog = prev })
	if _, err := sprintManagerIdentity(s); err != nil {
		t.Errorf("recorded agent does not resolve: %v", err)
	}
}

func TestSupervisorUnrecordedSeatKeepsFailSafe(t *testing.T) {
	// No record (a sprint handed off before the seat's agent was
	// recorded): the seat id is returned verbatim and the scorecard is
	// not recorded, with the reason stated, instead of crediting the
	// reviewer. The end itself still succeeds.
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "planner", kindStage, "renamed own conductor lease from pool-abc")
	if got := sprintManagerName(s); got != "pool-abc" {
		t.Fatalf("scored %s instead of pool-abc", got)
	}
	if _, err := sprintManagerIdentity(s); err == nil || !strings.Contains(err.Error(), "does not resolve") {
		t.Errorf("expected an unresolvable-manager error, got %v", err)
	}
}

func TestSupervisorNoHandoffScoresReviewer(t *testing.T) {
	s := &weaveStory{Reviewer: "planner", Owner: "planner", Lease: &weaveStoryLease{Holder: "planner"}}
	weaveStoryAppend(s, "planner", kindStage, "took conductor lease (was unclaimed)")
	if got := sprintManagerName(s); got != "planner" {
		t.Errorf("scored %s instead of planner", got)
	}
}

func TestSupervisorSteerIsNotStoryEvidence(t *testing.T) {
	const id = "abcd12345678"
	for _, kind := range []string{"coordination", "instruct"} {
		s := &weaveStory{Thread: []weaveComment{{Kind: kind, Body: "worker submitted story abcd1234 for merge/closure and reviewer accepted story abcd1234"}}}
		if sprintSubmissionEvidence(s, id) || sprintAcceptanceEvidence(s, id) {
			t.Errorf("%s supplied story evidence", kind)
		}
		s.Thread = []weaveComment{{Kind: kindSubmit, StoryID: id}, {Kind: kind, Body: "check whether reviewer rejected story abcd1234"}}
		if !sprintSubmissionEvidence(s, id) {
			t.Errorf("%s erased submission", kind)
		}
	}
}
