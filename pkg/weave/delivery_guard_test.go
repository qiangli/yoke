package weave

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/ladder"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

func deliveryGuardRoles(t *testing.T, assistant string) {
	t.Helper()
	old := bus.HostRoles
	t.Cleanup(func() { bus.HostRoles = old })
	bus.HostRoles = func() []bus.HostRole {
		return []bus.HostRole{{Label: "assistant", Holder: assistant}, {Label: "steward", Holder: "chief"}}
	}
}

func TestDeliveryGuardClaimAndDelegation(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	deliveryGuardRoles(t, "agent-a")
	st := addSprintStory(t, f, "scoped task")
	for _, target := range []string{"agent-a", "role:assistant", "member:chief", "steward", "tool-a:model-a"} {
		if err := todopkg.CheckSprintAssignment(1, st.ID, target); err == nil {
			t.Fatal("accepted assignment", target)
		}
	}
	if err := todopkg.CheckSprintAssignment(1, st.ID, "worker"); err != nil {
		t.Fatal(err)
	}
	if _, out, err := f.run(t, "claim", "1", st.ID, "--owner", "agent-a", "--force"); err == nil || !strings.Contains(out, "coordinates") {
		t.Fatalf("forced claim %q %v", out, err)
	}
	if got := storyNow(t, f, st.ID).Assignee; got != "" {
		t.Fatal(got)
	}
	if _, out, err := f.run(t, "claim", "1", st.ID, "--owner", "worker"); err != nil {
		t.Fatal(out, err)
	}
	if got := storyNow(t, f, st.ID).Assignee; got != "worker" {
		t.Fatal(got)
	}
	if err := checkAssignmentOwner("worker", "agent-a"); err == nil {
		t.Fatal("replaced existing worker")
	}
	if err := checkAssignmentOwner("worker", "worker"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEAVE_AGENT", "agent-a")
	it := &issue.Issue{Status: todopkg.StatusReady}
	setWeaveAssignee(it)
	if it.Assignee != "" || it.Status != todopkg.StatusReady {
		t.Fatal("registration self-assigned")
	}
	it.Assignee = "worker"
	setWeaveAssignee(it)
	if it.Assignee != "worker" {
		t.Fatal("registration replaced delegate")
	}
}

func TestDeliveryGuardAutomaticPicksAndNotice(t *testing.T) {
	newSprintLinkStoryFixture(t, false)
	deliveryGuardRoles(t, "agent-a")
	pool := []ladder.Entrant{}
	for _, name := range []string{"chief", "agent-a", "assistant", "steward", "worker"} {
		pool = append(pool, ladder.Entrant{Agent: name, Vendor: "tool-x", Band: 5, Free: true})
	}
	if picked := seatPanel(pool, 3, ""); len(picked) != 1 || picked[0].Agent != "worker" {
		t.Fatalf("%+v", picked)
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetErr(&out)
	wakeSprintReviewer(cmd, 1, "worker", "agent-a", "review it")
	if !strings.Contains(out.String(), "independent reviewer") {
		t.Fatal(out.String())
	}
	if _, err := checkPersonalReview(&weaveStory{Owner: "agent-a"}, "task", "agent-a", "worker"); err == nil || !strings.Contains(err.Error(), "manager") {
		t.Fatalf("%v", err)
	}
}

func TestDeliveryGuardWorkerConsumesOneScopedDecision(t *testing.T) {
	root, qdir, it := workerStoryFixture(t)
	deliveryGuardRoles(t, "worker")
	trace, err := weaveBriefTrace(it.Body)
	if err != nil {
		t.Fatal(err)
	}
	id := trace.Stories[0].ID
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetErr(&out)
	if err := weaveClaimWorkerStories(cmd, qdir, it); err == nil || !strings.Contains(err.Error(), "coordinates") {
		t.Fatalf("%v", err)
	}
	story, err := todopkg.ResolveRef(todopkg.RepoStore(root), id)
	if err != nil || story.Assignee != "" {
		t.Fatal(story, err)
	}
	m := deliveryMandate{Sprint: 1, Story: id, Role: "assistant", Holder: "worker", Action: "dispatch", Scope: "one bounded task", OwnerDecision: "isolated fixture", Issued: time.Now()}
	m.Revision, err = m.revision()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.change("issue"); err != nil {
		t.Fatal(err)
	}
	if err := weaveClaimWorkerStories(cmd, qdir, it); err != nil {
		t.Fatal(out.String(), err)
	}
	if err := weaveClaimWorkerStories(cmd, qdir, it); err == nil {
		t.Fatal("reused a personal dispatch decision")
	}
}

func TestDeliveryGuardAppointment(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	deliveryGuardRoles(t, "agent-a")
	if _, out, err := f.run(t, "add", "appointment", "--primary-goal", "appoint a manager", "--spec", "docs/test-plan.md"); err != nil {
		t.Fatal(out, err)
	}
	for _, args := range [][]string{{"start", "2", "--owner", "agent-a", "--for", "1h"}, {"take", "2", "--owner", "agent-a"}} {
		if _, out, err := f.run(t, args...); err == nil || !strings.Contains(out, "coordinates") {
			t.Fatal(args, out, err)
		}
	}
	q, err := loadWeaveQueue(f.board)
	if err != nil {
		t.Fatal(err)
	}
	if s := findWeaveStory(q, 2); s == nil || s.Lease != nil {
		t.Fatalf("unexpected appointment %+v", s)
	}
}

func TestDeliveryGuardPersonalReviewIsIndependent(t *testing.T) {
	f := newSprintLinkStoryFixture(t, false)
	deliveryGuardRoles(t, "reviewer")
	cat := fleetCatalog()
	for _, v := range []struct {
		name string
		band int
	}{{"author", 4}, {"reviewer", 5}, {"junior", 3}} {
		if err := cat.SaveTool(fleet.Tool{Name: "tool-" + v.name, Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: "sh", Launch: fleet.ToolLaunch{Exec: "sh --model {model} {prompt}"}}}); err != nil {
			t.Fatal(err)
		}
		if err := cat.SaveModel(fleet.Model{Name: "model-" + v.name, Band: v.band}); err != nil {
			t.Fatal(err)
		}
		if err := cat.SaveAgent(fleet.Agent{Name: v.name, Tool: "tool-" + v.name, Model: "model-" + v.name, Band: v.band}); err != nil {
			t.Fatal(err)
		}
	}
	s := &weaveStory{ID: 1, Owner: "manager"}
	check := func(who, worker, want string) {
		t.Helper()
		actor, err := checkPersonalReview(s, f.story.ID, who, worker)
		if want == "" {
			if err != nil || actor != "reviewer" {
				t.Fatal(actor, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s vs %s wanted %q, got %v", who, worker, want, err)
		}
	}
	check("reviewer", "author", "coordinates")
	t.Run("lower band", func(t *testing.T) {
		deliveryGuardRoles(t, "junior")
		check("junior", "author", "band")
	})
	m := deliveryMandate{Sprint: 1, Story: f.story.ID, Role: "assistant", Holder: "reviewer", Action: "review", Scope: "review this submission", OwnerDecision: "isolated fixture", Issued: time.Now()}
	var err error
	m.Revision, err = m.revision()
	if err != nil {
		t.Fatal(err)
	}
	if err := m.change("issue"); err != nil {
		t.Fatal(err)
	}
	check("assistant", "reviewer", "different vendor")
	check("assistant", "author", "")
	check("reviewer", "author", "coordinates")
}

func TestDeliveryRemedies(t *testing.T) {
	newSprintLinkStoryFixture(t, false)
	deliveryGuardRoles(t, "agent-a")
	for _, saved := range []string{"assistant", "agent-a", "chief"} {
		if err := checkHandoffReviewer(1, "builder", "", saved, false); err == nil || !strings.Contains(err.Error(), "--reviewer NAME") {
			t.Fatal(saved, err)
		}
	}
	it := &weaveItem{LaunchSpec: &weaveLaunchSpec{Agent: "chief"}}
	if err := weaveClaimWorkerStories(&cobra.Command{}, "", it); err == nil || strings.Contains(err.Error(), "sprint personal") || !strings.Contains(err.Error(), "conversation") {
		t.Fatal(err)
	}
	it.LaunchSpec.Agent = "worker"
	if err := weaveClaimWorkerStories(&cobra.Command{}, "", it); err != nil {
		t.Fatal(err)
	}
}
