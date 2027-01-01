package ask

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestQuestionsSkipAway(t *testing.T) {
	isolateNeeds(t)
	writeChainFixture(t, nil, "helper")
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	raiseAt := func(title string) Request {
		r, e := raiseNeed(NeedSpec{At: "steward", Kind: NeedInfo, Title: title}, now)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	r := raiseAt("Check the worker report")
	if r.Approval.Need.CurrentLink != "steward" {
		t.Fatal(r.Approval.Need)
	}
	if _, e := teamrun.Update(func(s *teamrun.State) error {
		s.Pauses = map[string]teamrun.PauseRequest{"session": {Name: "steward-agent", Ready: true}}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	climbAt(t, now.Add(time.Second))
	if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "assistant" || n.Holder != "helper" {
		t.Errorf("question still at %s", n.CurrentLink)
	}
	if fresh := raiseAt("Check another report"); fresh.Approval.Need.CurrentLink != "assistant" {
		t.Errorf("new question at %s", fresh.Approval.Need.CurrentLink)
	}
	if _, e := teamrun.Update(func(s *teamrun.State) error {
		s.Named = &teamrun.State{Scoped: true, State: teamrun.Stopped, Agents: []teamrun.Agent{{Name: "helper", ID: "two", State: teamrun.Ended, Kind: "interactive"}}}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		climbAt(t, now.Add(2*time.Second))
	}
	got := mustFind(t, r.ID)
	if n := got.Approval.Need; n.CurrentLink != "owner" || n.Title != r.Approval.Need.Title || n.Holder != "olivia" {
		t.Fatal(n)
	}
	if _, ok := LoadDecision(r.ID); ok {
		t.Fatal("routing inferred consent")
	}
	assertOwnerClimbNotice(t, r.ID)
}

func TestManagerQuestionsDuringCover(t *testing.T) {
	isolateNeeds(t)
	writeChainFixture(t, nil, "helper")
	if _, e := SetDelegation(Delegation{To: "pat", Kinds: []string{NeedInfo}}); e != nil {
		t.Fatal(e)
	}
	setSprintSeats(t, role.SprintSeat{Number: 1014, Open: true, Holder: "alpha", Liveness: role.LivenessLive})
	now := time.Now().Truncate(time.Second)
	ask := func(title, kind string) Request {
		r, e := raiseNeed(NeedSpec{Kind: kind, Title: title, At: "conductor:1014", Sprint: "1014"}, now)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	r := ask("Who can review this? ", NeedInfo)
	if n := r.Approval.Need; n.CurrentLink != "conductor:1014" {
		t.Fatal(n)
	}
	_, e := teamrun.Update(func(s *teamrun.State) error {
		s.Pauses = map[string]teamrun.PauseRequest{"one": {Name: "alpha", Ready: true}}
		s.Away = map[int64]teamrun.ManagerAbsence{1014: {Holder: "alpha", Elapsed: 30 * time.Minute, Key: "test", Notified: true}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	climbAt(t, now.Add(time.Minute))
	if n := mustFind(t, r.ID).Approval.Need; n.CurrentLink != "steward" || n.Holder != "pat" {
		t.Fatal(n)
	}
	if n := ask("Another worker question", NeedInfo).Approval.Need; n.Holder != "pat" {
		t.Fatal(n)
	}
	if n := ask("Outside the delegation", NeedDecision).Approval.Need; n.Holder != "helper" {
		t.Fatal(n)
	}
	if _, e := teamrun.Update(func(s *teamrun.State) error { s.Pauses = nil; return nil }); e != nil {
		t.Fatal(e)
	}
	if n := ask("After return", NeedInfo).Approval.Need; n.Holder != "alpha" {
		t.Fatal(n)
	}
}
