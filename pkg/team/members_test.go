package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
)

func TestShowMembers(t *testing.T) {
	fixture(t)
	home := os.Getenv("BASHY_HOME")
	dir := filepath.Join(home, "fleet", "pool")
	write := func(name, data string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	type record struct {
		Members     []Member `json:"members"`
		Unavailable string   `json:"members_unavailable"`
	}
	show := func(args ...string) (r record, out string) {
		t.Helper()
		out = run(t, append([]string{"show", "--json"}, args...)...)
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
		return r, out
	}
	if r, _ := show(); r.Members == nil || len(r.Members) != 0 {
		t.Fatalf("a new outpost has no members yet: %+v", r)
	}
	if out := run(t, "show"); strings.Contains(out, "member") {
		t.Fatalf("a new outpost lists members: %s", out)
	}

	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "tm-builder", Nick: "Bea", Tool: "codex", Model: "one"},
		{Name: "tm-reviewer", Nick: "Rex", Tool: "claude", Model: "two"},
		{Name: "tm-stranger", Tool: "claude", Model: "two"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	write("settings.json", `{"bindings":["tm-builder","tm-reviewer"]}`)
	write("state.json", `{"sessions":[{"id":"pool-a","agent":{"name":"tm-builder"},"state":"leased","lease":"SECRET-TOKEN","request":{"band":4,"repo":"x","role":"manager","sprint":7}}]}`)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 7, Holder: "pool-a", Liveness: role.LivenessLive}}, nil
	}
	r, out := show()
	if strings.Contains(out, "SECRET-TOKEN") {
		t.Fatal("the record reveals a lease token")
	}
	if len(r.Members) != 2 {
		t.Fatalf("want the two enabled members, got %+v", r.Members)
	}
	b, v := r.Members[0], r.Members[1]
	if b.Name != "tm-builder" || b.ID == "" || b.Nick != "Bea" || b.Tool != "codex" || b.Model != "one" || !b.Bench ||
		b.State != "leased" || b.Role != "manager" || b.Session != "pool-a" || b.Sprint != 7 || !slices.Equal(b.Seats, []string{"conductor:7"}) {
		t.Fatalf("leased member: %+v", b)
	}
	if v.Name != "tm-reviewer" || v.State != "idle" || v.Session != "" || len(v.Seats) != 0 {
		t.Fatalf("idle member: %+v", v)
	}
	if r, _ := show("--scope", "sprint:7"); len(r.Members) != 1 || r.Members[0].Name != "tm-builder" {
		t.Fatalf("members of one sprint: %+v", r.Members)
	}
	if out := run(t, "show"); !strings.Contains(out, "member Bea (tm-builder)  codex:one  leased as manager, session pool-a, sprint 7") {
		t.Fatalf("plain view: %s", out)
	}

	// An unreadable pool is said, never shown as an empty team.
	write("state.json", "{")
	if r, _ := show(); !strings.Contains(r.Unavailable, "bashy fleet pool status") {
		t.Fatalf("unreadable pool: %+v", r)
	}
	if out := run(t, "show"); !strings.Contains(out, "steward") || !strings.Contains(out, "members unavailable") {
		t.Fatalf("unreadable pool, plain: %s", out)
	}
}

// A manager started from another member's session records that session with the
// seat. The seat belongs to the member it names, not to whoever started it.
func TestSeatBelongsToTheNamedManager(t *testing.T) {
	fixture(t)
	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "tm-manager", Nick: "Mia", Tool: "codex", Model: "one"},
		{Name: "tm-supervisor", Nick: "Sue", Tool: "claude", Model: "two"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	store := fleet.NewInstanceStore(t.TempDir())
	old := bus.InstanceStoreFn
	bus.InstanceStoreFn = func() *fleet.InstanceStore { return store }
	t.Cleanup(func() { bus.InstanceStoreFn = old })
	inst, err := store.Open(fleet.Family{Name: "tm-supervisor", Display: "tm-supervisor", Policy: fleet.PolicySingle, Bindings: []string{"claude:two"}}, fleet.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 7, Holder: "tm-manager", HolderInstance: inst.UUID, Liveness: role.LivenessLive},
			{Number: 8, Holder: "tm-supervisor", HolderInstance: inst.UUID, Liveness: role.LivenessLive},
			{Number: 9, Holder: inst.UUID, HolderInstance: inst.UUID, Liveness: role.LivenessLive},
		}, nil
	}
	var r struct {
		Members []Member `json:"members"`
	}
	if err := json.Unmarshal([]byte(run(t, "show", "--json")), &r); err != nil {
		t.Fatal(err)
	}
	seats := map[string][]string{}
	for _, m := range r.Members {
		seats[m.Name] = m.Seats
	}
	if !slices.Equal(seats["tm-manager"], []string{"conductor:7"}) || !slices.Equal(seats["tm-supervisor"], []string{"conductor:8", "conductor:9"}) {
		t.Fatalf("seats: %v", seats)
	}
}

// The recorded session still tells which of a member's own sessions, and which
// of several members on one binding, holds the seat.
func TestSeatHolderKeepsTheExactSession(t *testing.T) {
	fixture(t)
	cat := fleet.New()
	for _, a := range []fleet.Agent{
		{Name: "tm-manager", Tool: "codex", Model: "one"},
		{Name: "tm-builder", Tool: "claude", Model: "two"},
		{Name: "tm-second", Tool: "claude", Model: "two"},
		{Name: "claude-three", Tool: "claude", Model: "three", RecordLifecycle: fleet.RecordLifecycle{Retired: &fleet.Retirement{}}},
		{Name: "tm-three", Tool: "claude", Model: "three"},
		{Name: "pool-a", ClonedFrom: "tm-builder", Ephemeral: true, Tool: "claude", Model: "two"},
		{Name: "pool-b", ClonedFrom: "tm-builder", Ephemeral: true, Tool: "claude", Model: "two"},
	} {
		if err := cat.SaveAgent(a); err != nil {
			t.Fatal(err)
		}
	}
	rows := []Member{{Name: "tm-builder", Session: "pool-a"}, {Name: "tm-builder", Session: "pool-b"}, {Name: "tm-builder", Session: "pool-gone"}}
	inst := func(family, label string) fleet.Instance { return fleet.Instance{Family: family, Label: label} }
	retired := inst("tm-builder", "tm-manager") // its label went to a newer member
	retired.Retired = "2026-12-30T00:00:00Z"
	for _, tc := range []struct {
		what, name, want string
		inst             fleet.Instance
	}{
		{"a member's second pool session", "tm-builder", "pool-b", inst("pool-b", "pool-b")},
		{"a pool session started another manager", "tm-manager", "tm-manager", inst("pool-b", "pool-b")},
		{"the same after that session left the catalog", "tm-manager", "tm-manager", inst("pool-gone", "pool-gone")},
		{"a member's session without a catalog entry", "tm-builder", "pool-gone", inst("pool-gone", "pool-gone")},
		{"an unnamed vendor session started the manager", "tm-manager", "tm-manager", inst("claude", "claude-fe3dfc72")},
		{"a second member on a shared binding", "claude:two", "tm-second", inst("tm-second", "tm-second")},
		{"the binding's own name is retired", "claude:three", "tm-three", inst("tm-three", "tm-three")},
		{"a retired session's label has a new owner", "tm-builder", "tm-builder", retired},
		{"the seat names a session, not a member", "uuid-of-the-session", "tm-second", inst("tm-second", "tm-second")},
	} {
		if got := seatHolder(cat, rows, tc.name, tc.inst); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
	}
}
