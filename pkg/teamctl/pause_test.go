package teamctl

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
)

func TestNamedPauseStatus(t *testing.T) {
	namedFixture(t)
	join(t, room.Card{ID: "one", Mode: "interactive", Nick: "alpha"})
	c, _ := room.PeekMember("one")
	v := inventory{live: []teamrun.Agent{{Name: "alpha", ID: c.ID, Session: sessionOf(c), Kind: "interactive"}}, members: []team.Member{{Name: "alpha", Bench: true}}}
	inspectNamed = func() (inventory, error) { return v, nil }
	if !strings.Contains(strings.Join(Actions()["alpha"], ","), "pause") {
		t.Error(Actions())
	}
	if out, e := runTeam(t, "pause", "alpha"); e == nil || !strings.Contains(e.Error(), "one") {
		t.Fatal("unreachable session needs individual error", out, e)
	}
	if out, e := runTeam(t, "status", "alpha"); e != nil || !strings.Contains(out, "pause requested") {
		t.Fatal(out, e)
	}
}
func TestResumeSaved(t *testing.T) {
	namedFixture(t)
	a := teamrun.Agent{Name: "alpha", ID: "old", Kind: "interactive", Conversation: "same"}
	inspectNamed = func() (inventory, error) { return inventory{saved: []teamrun.Agent{a}}, nil }
	called := 0
	launchNamed = func(_ context.Context, x teamrun.Agent) (string, error) {
		called++
		if x.Conversation != "same" {
			t.Fatal(x)
		}
		return "restored", nil
	}
	if out, err := runTeam(t, "resume", "alpha"); err != nil {
		t.Fatal(out, err)
	}
	if called != 1 {
		t.Fatal("resume did not use start")
	}
}
func TestRequireTeamName(t *testing.T) {
	namedFixture(t)
	for _, verb := range []string{"stop", "start", "pause", "resume", "restart"} {
		if _, e := runTeam(t, verb, "--with-team"); e == nil || !strings.Contains(e.Error(), "NAME") {
			t.Error(verb, e)
		}
	}
}
func TestTeamOrderApproval(t *testing.T) {
	for _, change := range []string{"new", "finished", "unchanged", "no", "failed"} {
		t.Run(change, func(t *testing.T) {
			namedFixture(t)
			v := inventory{live: []teamrun.Agent{{Name: "alpha", ID: "one", Start: "1", Workers: []teamrun.WorkerRef{{Name: "beta", ID: "two"}}}, {Name: "beta", ID: "two", Start: "2"}}, members: []team.Member{{Name: "alpha", Nick: "Gita"}, {Name: "beta", Nick: "Quill"}}}
			inspectNamed = func() (inventory, error) { return v, nil }
			proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "assistant", Start: "x"}, nil }
			yes, held, send := ownerYes, holdsSeat, tellPause
			t.Cleanup(func() { ownerYes, holdsSeat, tellPause = yes, held, send })
			holdsSeat = func(s string) (bool, error) { return s == "assistant", nil }
			asked := 0
			ownerYes = func(_ context.Context, _, q string, _ func(ask.Request)) (string, error) {
				asked++
				if q != "Pause Gita and the team: Quill?" {
					t.Error(q)
				}
				switch change {
				case "no":
					return "", errors.New("denied")
				case "new":
					v.live[0].Workers = append(v.live[0].Workers, teamrun.WorkerRef{Name: "delta", ID: "three"})
					v.live = append(v.live, teamrun.Agent{Name: "delta", ID: "three"})
				case "finished":
					v.live = v.live[:1]
				}
				return "yes", nil
			}
			var seen []string
			tellPause = func(a teamrun.Agent, msg string) error {
				seen = append(seen, a.Name)
				if change == "failed" {
					return errors.New("busy")
				}
				st, _ := teamrun.Load()
				if !slices.Contains(st.Closing, "one") {
					t.Error("manager still open")
				}
				return teamrun.Acknowledge(a.ID, a.Start, st.Pauses[a.ID].Token)
			}
			_, err := runTeam(t, "pause", "alpha", "--with-team")
			if asked != 1 {
				t.Fatal(asked, err)
			}
			switch change {
			case "new", "no":
				if err == nil || len(seen) > 0 || change == "new" && !strings.Contains(err.Error(), "delta") {
					t.Fatal(err, seen)
				}
			case "failed":
				if err == nil || strings.Join(seen, ",") != "beta" {
					t.Fatal(err, seen)
				}
			case "finished":
				if err != nil || strings.Join(seen, ",") != "alpha" {
					t.Fatal(err, seen)
				}
			default:
				if err != nil || strings.Join(seen, ",") != "beta,alpha" {
					t.Fatal(err, seen)
				}
			}
		})
	}
}

func TestPauseGeneration(t *testing.T) {
	namedFixture(t)
	send := tellPause
	t.Cleanup(func() { tellPause = send })
	tellPause = func(teamrun.Agent, string) error { return nil }
	a := teamrun.Agent{Name: "alpha", ID: "one", Session: "first", Start: "s", Kind: "interactive"}
	inspectNamed = func() (inventory, error) { return inventory{live: []teamrun.Agent{a}}, nil }
	if _, e := runTeam(t, "pause", "alpha"); e != nil {
		t.Fatal(e)
	}
	st, _ := teamrun.Load()
	token := st.Pauses["one"].Token
	if teamrun.MayLaunch("alpha") == nil || teamrun.MayLaunch("beta") != nil || teamrun.Acknowledge("one", "other", token) == nil {
		t.Fatal(st)
	}
	if e := teamrun.Acknowledge("one", "s", token); e != nil {
		t.Fatal(e)
	}
	if s, e := runTeam(t, "status", "alpha"); e != nil || !strings.Contains(s, "one paused") {
		t.Fatal(s, e)
	}
	if _, e := runTeam(t, "resume", "alpha"); e != nil {
		t.Fatal(e)
	}
	if _, e := runTeam(t, "pause", "alpha"); e != nil {
		t.Fatal(e)
	}
	if teamrun.Acknowledge("one", "s", token) == nil {
		t.Fatal("old answer accepted")
	}
}
func TestGroupRestartOrder(t *testing.T) {
	namedFixture(t)
	a, b := child(t, "exec sleep 60"), child(t, "exec sleep 60")
	a.Kind, b.Kind = "interactive", "foreman"
	a.Name, a.ID = "boss", "manager"
	b.Name, b.ID = "worker", "helper"
	a.Session, b.Session = "a", "b"
	a.Workers = []teamrun.WorkerRef{{Name: b.Name, ID: b.ID, Session: b.Session}}
	inspectNamed = func() (inventory, error) {
		st, e := teamrun.Load()
		var v inventory
		if st.Named != nil {
			v.saved = st.Named.Back()
		}
		for _, x := range []teamrun.Agent{a, b} {
			if sameProcess(x) {
				v.live = append(v.live, x)
			}
		}
		return v, e
	}
	var order []string
	launchNamed = func(_ context.Context, x teamrun.Agent) (string, error) {
		if sameProcess(a) || sameProcess(b) {
			t.Fatal("started before stop completed")
		}
		order = append(order, x.Name)
		return "returned", nil
	}
	p, e := PreviewGroup("restart", "boss")
	if e != nil {
		t.Fatal(e)
	}
	_, e = runGroup(t.Context(), bus.ProvenCaller{Person: true}, p, teamrun.Options{Limit: time.Millisecond}, false)
	if e != nil || strings.Join(order, ",") != "boss,worker" {
		t.Fatal(e, order)
	}
}

func TestGroupPauseReturn(t *testing.T) {
	namedFixture(t)
	v := inventory{live: []teamrun.Agent{
		{Name: "alpha", ID: "one", Start: "1", Workers: []teamrun.WorkerRef{{Name: "beta", ID: "two"}, {Name: "third", ID: "three"}}},
		{Name: "beta", ID: "two", Start: "2"}, {Name: "third", ID: "three", Start: "3"}}}
	inspectNamed = func() (inventory, error) { return v, nil }
	send := tellPause
	t.Cleanup(func() { tellPause = send })
	var seen []string
	tellPause = func(a teamrun.Agent, msg string) error {
		seen = append(seen, a.Name)
		if strings.Contains(msg, "--ack") {
			st, _ := teamrun.Load()
			return teamrun.Acknowledge(a.ID, a.Start, st.Pauses[a.ID].Token)
		}
		return nil
	}
	if _, e := runTeam(t, "pause", "third"); e != nil {
		t.Fatal(e)
	}
	seen = nil
	for _, action := range []string{"pause", "resume"} {
		plan, e := PreviewGroup(action, "alpha")
		if e != nil {
			t.Fatal(e)
		}
		if _, e := OwnerGroup(t.Context(), plan); e != nil {
			t.Fatal(e)
		}
	}
	if strings.Join(seen, ",") != "beta,alpha,alpha,beta" || teamrun.MayLaunch("third") == nil || teamrun.MayLaunch("alpha") != nil {
		t.Fatal(seen)
	}
}
func TestGroupIncludesLease(t *testing.T) {
	namedFixture(t)
	v := inventory{live: []teamrun.Agent{{Name: "alpha", ID: "one", Workers: []teamrun.WorkerRef{{Name: "beta", ID: "two"}}}}, members: []team.Member{{Name: "beta", Session: "two", State: "leased", Bench: true}}}
	p, e := v.group("stop", "alpha", teamrun.State{State: teamrun.Running})
	if e != nil || !slices.Equal(p.Names, []string{"beta", "alpha"}) {
		t.Fatal(p, e)
	}
}
