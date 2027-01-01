//go:build !windows

package teamctl

import (
	"bytes"
	"context"
	"errors"
	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/meet"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
	"os"
	"strings"
	"testing"
)

type approvalSteward struct {
	meet.StewardHostControl
	st meet.StewardStatus
}

func (h *approvalSteward) Status(context.Context) (meet.StewardStatus, error) { return h.st, nil }

func namedFixture(t *testing.T) {
	oldHost := meet.StewardHost
	t.Cleanup(func() { meet.StewardHost = oldHost })
	meet.StewardHost = &approvalSteward{st: meet.StewardStatus{Running: true, Agent: "current", Members: map[string]string{"alpha": meet.StewardMemberOK}}}
	private(t)
	p, l, i, a, e, b := proveCaller, listMembers, inspectNamed, assignRole, editMembership, launchNamed
	t.Cleanup(func() {
		proveCaller, listMembers, inspectNamed, assignRole, editMembership, launchNamed = p, l, i, a, e, b
	})
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	listMembers = func() ([]team.Member, []team.AssistantCandidate, error) {
		return []team.Member{{Name: "alpha", Bench: true}}, []team.AssistantCandidate{{Name: "beta"}}, nil
	}
}
func runTeam(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := team.NewTeamCmd()
	Register(cmd)
	var b bytes.Buffer
	cmd.SetOut(&b)
	cmd.SetErr(&b)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return b.String(), err
}
func TestNamedTeamScope(t *testing.T) {
	namedFixture(t)
	join(t, room.Card{ID: "own", Mode: "interactive", Nick: "alpha"})
	c, _ := room.PeekMember("own")
	a := teamrun.Agent{ID: c.ID, Session: sessionOf(c), Name: "alpha", Kind: c.Mode}
	other := teamrun.Agent{ID: "unrelated", Name: "beta"}
	v := inventory{live: []teamrun.Agent{a, other}, members: []team.Member{{Name: "alpha", Nick: "same"}, {Name: "beta", Nick: "same"}}}
	inspectNamed = func() (inventory, error) { return v, nil }
	for _, raw := range []string{"", " ", "unknown", "same", "+0"} {
		if _, e := runTeam(t, "stop", raw); e == nil {
			t.Fatal("accepted", raw)
		}
	}
	if s, _, e := v.selectName("alpha"); e != nil || len(s.live) != 1 || s.live[0].ID != "own" {
		t.Fatal(s, e)
	}
	if err := authorized(bus.ProvenCaller{Session: c.ID, Start: c.HolderStart}, a, true); err != nil {
		t.Fatal(err)
	}
	if err := authorized(bus.ProvenCaller{Session: c.ID, Start: "old"}, a, true); err == nil {
		t.Fatal("stale session allowed")
	}
	if err := authorized(bus.ProvenCaller{Session: "peer", Start: "x"}, a, true); err == nil {
		t.Fatal("peer allowed")
	}
	if _, err := teamrun.Update(func(s *teamrun.State) error { s.State = teamrun.Stopped; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, e := runTeam(t, "start", "alpha"); !errors.Is(e, teamrun.ErrDown) {
		t.Fatal(e)
	}
}
func TestNamedStatus(t *testing.T) {
	namedFixture(t)
	inspectNamed = func() (inventory, error) {
		return inventory{
			live:    []teamrun.Agent{{Name: "a", ID: "one", Kind: "interactive"}, {Name: "a", ID: "two", Kind: "weave", Task: "test work"}, {Name: "b", ID: "secret"}, {Name: "a", ID: "three", Kind: "foreman"}},
			saved:   []teamrun.Agent{{Name: "a", ID: "four", Kind: "steward"}},
			members: []team.Member{{Name: "a", Session: "one", Activity: "idle"}, {Name: "a", Session: "two", Activity: "working"}, {Name: "a", Session: "three", Activity: "waiting_owner"}}}, nil
	}
	out, e := runTeam(t, "status", "a")
	for _, want := range []string{"open idle", "open running test work", "open requires_action", "saved unknown"} {
		if e != nil || !strings.Contains(out, want) || strings.Contains(out, "secret") {
			t.Fatal(out, e)
		}
	}
}
func TestNamedRestart(t *testing.T) {
	namedFixture(t)
	a := child(t, "exec sleep 60")
	a.Kind = "interactive"
	a.Session = "child"
	a.Conversation = "saved"
	a.Sandbox = "read-only"
	a.Workers = []teamrun.WorkerRef{{Name: "helper", ID: "independent", Session: "first"}}
	sibling := child(t, "exec sleep 60")
	defer (live{}).Kill(sibling)
	inspectNamed = func() (inventory, error) {
		if sameProcess(a) {
			return inventory{live: []teamrun.Agent{a}}, nil
		}
		st, e := teamrun.Load()
		if e != nil || st.Named == nil {
			return inventory{}, errors.New("missing saved state")
		}
		return inventory{saved: st.Named.Back()}, nil
	}
	starts := 0
	launchNamed = func(ctx context.Context, b teamrun.Agent) (string, error) {
		if sameProcess(a) || b.Conversation != "saved" || b.Sandbox != "read-only" || !strings.Contains(b.Note, "Worker helper: unknown") {
			t.Fatal(b)
		}
		starts++
		return "returned", nil
	}
	if out, e := runTeam(t, "start", "x"); e == nil || starts != 0 {
		t.Fatal(out, e)
	}
	out, e := runTeam(t, "restart", "x", "--time=1ms")
	if e != nil || starts != 1 || !sameProcess(sibling) || teamrun.MayStart() != nil {
		t.Fatal(out, e)
	}
	if _, e := runTeam(t, "start", "x"); e == nil || starts != 1 {
		t.Fatal("duplicate launch")
	}
}
func TestMemberCommands(t *testing.T) {
	namedFixture(t)
	var calls []string
	editMembership = func(_ context.Context, verb, name string) error { calls = append(calls, verb+" "+name); return nil }
	for _, a := range []string{"add beta", "rm alpha"} {
		if _, e := runTeam(t, append([]string{"member"}, strings.Fields(a)...)...); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := runTeam(t, "member", "rm", "beta"); e == nil {
		t.Fatal("unknown member")
	}
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "agent"}, nil }
	if _, e := runTeam(t, "member", "add", "beta"); e == nil || strings.Join(calls, ",") != "add beta,rm alpha" {
		t.Fatal(calls)
	}
}
func TestTeamRoleCommands(t *testing.T) {
	namedFixture(t)
	var calls []string
	assignRole = func(_ context.Context, role, name, confirm string, n int64) (string, error) {
		if name != "alpha" || role == "steward" && confirm != "17" || role == "conductor:14" && n != 14 {
			t.Fatal(role, name, confirm, n)
		}
		calls = append(calls, role)
		return "ok", nil
	}
	for _, role := range []string{"assistant", "steward", "conductor:14"} {
		args := []string{"assign", role, "--to", "alpha"}
		if role == "steward" {
			args = append(args, "--confirm", "17")
		}
		if _, e := runTeam(t, args...); e != nil {
			t.Fatal(role, e)
		}
	}
	if _, e := runTeam(t, "assign", "conductor:0", "--to", "alpha"); e == nil {
		t.Fatal("zero sprint")
	}
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "peer"}, nil }
	if _, e := runTeam(t, "assign", "steward", "--to", "alpha"); e == nil || len(calls) != 3 {
		t.Fatal(calls)
	}
}

func TestNamedOwnerThroughChat(t *testing.T) {
	namedFixture(t)
	join(t, room.Card{ID: "direct", Mode: "interactive"})
	oldYes, oldOpened, oldHeld := ownerYes, openedByPerson, holdsSeat
	t.Cleanup(func() { ownerYes, openedByPerson, holdsSeat = oldYes, oldOpened, oldHeld })
	openedByPerson = func(c room.Card) bool { return c.ID == "direct" }
	holdsSeat = func(string) (bool, error) { return false, nil }
	c, _ := room.PeekMember("direct")
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: c.ID, Start: c.HolderStart}, nil }
	var questions []string
	approved := true
	ownerYes = func(_ context.Context, _, title string, _ func(ask.Request)) (string, error) {
		// The owner may answer tomorrow. Do not hold the computer's restoration lock.
		release, e := teamrun.Restoring()
		if e != nil {
			t.Fatal(e)
		}
		release()
		questions = append(questions, title)
		if !approved {
			return "", errors.New("declined")
		}
		return "yes", nil
	}
	actions := 0
	assignRole = func(context.Context, string, string, string, int64) (string, error) { actions++; return "ok", nil }
	editMembership = func(context.Context, string, string) error { actions++; return nil }
	inspectNamed = func() (inventory, error) {
		return inventory{saved: []teamrun.Agent{{Name: "alpha", ID: "first"}, {Name: "alpha", ID: "second"}}}, nil
	}
	launchNamed = func(context.Context, teamrun.Agent) (string, error) { actions++; return "started", nil }
	for _, order := range []struct{ args, who, what string }{{"member add beta", "beta", "add"}, {"member rm alpha", "alpha", "remove"}, {"assign steward --to alpha", "alpha", "steward"}, {"assign assistant --to alpha", "alpha", "assistant"}, {"assign conductor:123 --to alpha", "alpha", "123"}, {"start alpha", "alpha", "start"}} {
		before := len(questions)
		if out, e := runTeam(t, strings.Fields(order.args)...); e != nil {
			t.Errorf("%s: %s %v", order.args, out, e)
			continue
		}
		if len(questions) != before+1 || !strings.Contains(questions[before], order.who) || !strings.Contains(strings.ToLower(questions[before]), order.what) {
			t.Fatal(questions)
		}
	}
	approved = false
	if _, e := runTeam(t, "member", "rm", "alpha"); e == nil || actions != 7 || len(questions) != 7 {
		t.Fatal(actions, questions, e)
	}
}

func TestNamedSelf(t *testing.T) {
	for _, kind := range []string{"foreman", "interactive"} {
		for _, verb := range []string{"stop", "restart"} {
			t.Run(kind+verb, func(t *testing.T) {
				namedFixture(t)
				join(t, room.Card{ID: "myself", Mode: kind})
				c, _ := room.PeekMember("myself")
				proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: c.ID, Start: c.HolderStart}, nil }
				inspectNamed = func() (inventory, error) {
					return inventory{live: []teamrun.Agent{{Name: "alpha", Kind: kind, ID: c.ID, Session: sessionOf(c), PID: 1 << 30, Start: "gone"}}}, nil
				}
				_, err := runTeam(t, verb, "alpha", "--time=1ms")
				st, _ := teamrun.Load()
				if err == nil || !strings.Contains(err.Error(), "supervisor or the personal assistant") || !strings.Contains(err.Error(), "bashy team "+verb+" alpha") || st.Named != nil {
					t.Fatal(err, st.Named)
				}
			})
		}
	}
}
func TestNamedCancel(t *testing.T) {
	namedFixture(t)
	_, e := teamrun.Update(func(s *teamrun.State) error {
		s.Named = &teamrun.State{Scoped: true, Driver: os.Getpid(), State: teamrun.Stopping, Agents: []teamrun.Agent{{ID: "win", Name: "alpha", State: teamrun.Asked}}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := runTeam(t, "stop", "beta", "--cancel"); e == nil {
		t.Fatal("wrong target")
	}
	if _, e := runTeam(t, "stop", "alpha", "--cancel"); e != nil {
		t.Fatal(e)
	}
	st, _ := teamrun.Load()
	if st.Named.State == teamrun.Stopping || st.State != teamrun.Running {
		t.Fatal(st)
	}
}

func TestOrderEligibility(t *testing.T) {
	for _, tc := range []struct{ command, change string }{
		{"assign steward --to alpha", "need number"},
		{"assign steward --to alpha --confirm 17", "allowed"},
		{"assign steward --to alpha --confirm 17", "new epoch"},
		{"member add beta", "gone"},
		{"member add beta", "busy reaches handler"},
		{"assign assistant --to alpha", "busy reaches handler"},
		{"assign steward --to alpha --confirm 17", "busy reaches handler"},
		{"member rm alpha", "busy reaches handler"},
		{"assign assistant --to alpha", "gone"},
		{"assign conductor:12 --to alpha", "busy"},
	} {
		t.Run(tc.command+" "+tc.change, func(t *testing.T) {
			namedFixture(t)
			host := meet.StewardHost.(*approvalSteward)
			host.st.Running = false
			host.st.Epoch = 17
			yes, held := ownerYes, holdsSeat
			t.Cleanup(func() { ownerYes, holdsSeat = yes, held })
			proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "trusted", Start: "one"}, nil }
			holdsSeat = func(label string) (bool, error) { return label == "assistant", nil }
			questions, actions := 0, 0
			ownerYes = func(context.Context, string, string, func(ask.Request)) (string, error) {
				questions++
				switch tc.change {
				case "gone":
					listMembers = func() ([]team.Member, []team.AssistantCandidate, error) { return nil, nil, nil }
				case "busy", "busy reaches handler":
					listMembers = func() ([]team.Member, []team.AssistantCandidate, error) {
						return []team.Member{{Name: "alpha", Bench: true, State: "leased"}, {Name: "beta", State: "leased"}}, []team.AssistantCandidate{{Name: "beta"}}, nil
					}
				case "new epoch":
					host.st.Epoch++
				}
				return "yes", nil
			}
			assignRole = func(context.Context, string, string, string, int64) (string, error) { actions++; return "ok", nil }
			editMembership = func(context.Context, string, string) error { actions++; return nil }
			_, err := runTeam(t, strings.Fields(tc.command)...)
			switch tc.change {
			case "need number":
				if questions != 0 || actions != 0 || err == nil || !strings.Contains(err.Error(), "--confirm 17") {
					t.Fatal(questions, actions, err)
				}
			case "allowed", "busy reaches handler":
				if questions != 1 || actions != 1 || err != nil {
					t.Fatal(questions, actions, err)
				}
			default:
				if questions != 1 || actions != 0 || err == nil {
					t.Fatal(questions, actions, err)
				}
			}
		})
	}
}

func TestBriefSavedSession(t *testing.T) {
	namedFixture(t)
	a := teamrun.Agent{Name: "alpha", ID: "saved", Session: "old", Kind: "interactive", Conversation: "fixture-history", Sandbox: "read-only"}
	inv := inventory{members: []team.Member{{Name: "alpha", Bench: true}}}
	inspectNamed = func() (inventory, error) { return inv, nil }
	calls := 0
	launchNamed = func(_ context.Context, got teamrun.Agent) (string, error) {
		calls++
		if got.Conversation != a.Conversation || got.Sandbox != a.Sandbox || got.ID != a.ID {
			t.Fatal(got)
		}
		return "restored", nil
	}
	if ok, err := StartSavedForBrief(t.Context(), "alpha"); err != nil || ok || calls != 0 {
		t.Fatal(ok, err)
	}
	inv.saved = []teamrun.Agent{a, a}
	if _, err := StartSavedForBrief(t.Context(), "alpha"); err == nil || calls != 0 {
		t.Fatal("ambiguous", err)
	}
	inv.saved = []teamrun.Agent{a}
	if ok, err := StartSavedForBrief(t.Context(), "alpha"); err != nil || !ok || calls != 1 {
		t.Fatal(ok, err, calls)
	}
}
