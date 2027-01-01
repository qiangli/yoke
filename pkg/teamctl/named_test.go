//go:build !windows

package teamctl

import (
	"bytes"
	"context"
	"errors"
	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/room"
	"github.com/qiangli/yoke/pkg/team"
	"github.com/qiangli/yoke/pkg/teamrun"
	"strings"
	"testing"
)

func namedFixture(t *testing.T) {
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
