package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
