package team

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/steward"
)

func fixture(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "BASHY_HOME"} {
		t.Setenv(key, home)
	}
	for _, key := range []string{"BASHY_INSTANCE", "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT", "WEAVE_STORY"} {
		t.Setenv(key, "")
	}
	for _, key := range fleet.MarkerEnvs() {
		t.Setenv(key, "")
	}
	for key, dir := range map[string]string{
		"BASHY_MB_DIR": "mb", "BASHY_ROOM_DIR": "room", "BASHY_BUS_DIR": "bus", "BASHY_FLEET_DIR": "fleet",
	} {
		t.Setenv(key, filepath.Join(home, dir))
	}
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/test-owner")
	prevSprintSeats, prevHostSeats, prevFleetNames := role.SprintSeats, hostSeats, bus.FleetNames
	t.Cleanup(func() {
		role.SprintSeats, hostSeats, bus.FleetNames = prevSprintSeats, prevHostSeats, prevFleetNames
	})
	role.SprintSeats = nil
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward"}, steward.LivenessVacant, nil
	}
	bus.FleetNames = func() []string { return []string{"worker-fixture", "conductor-fixture", "genie"} }
	return filepath.Join(home, "team", "roles.json")
}

func invoke(args ...string) (string, error) {
	cmd := NewTeamCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := invoke(args...)
	if err != nil {
		t.Fatalf("team %v: %v\n%s", args, err, out)
	}
	return out
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func refuseWrite(t *testing.T, path, cause, fix string, args ...string) {
	t.Helper()
	before := read(t, path)
	out, err := invoke(args...)
	var denied *refusal
	if !errors.As(err, &denied) || !strings.Contains(denied.cause, cause) ||
		!strings.Contains(denied.fix, fix) || !strings.Contains(out, "\n  fix: ") {
		t.Fatalf("team %v: want %q and fix %q, got %v\n%s", args, cause, fix, err, out)
	}
	if !bytes.Equal(read(t, path), before) {
		t.Fatalf("team %v changed the store after refusing the write", args)
	}
}

func useAgent(t *testing.T, name string) {
	t.Helper()
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/"+name)
	t.Setenv("BASHY_AGENT", name)
}

func TestGraftRefusalsLeaveStoreIntact(t *testing.T) {
	path := fixture(t)
	for i := 1; i <= maxDepth; i++ {
		parent := "steward"
		if i > 1 {
			parent = fmt.Sprintf("r%d", i-1)
		}
		run(t, "add", fmt.Sprintf("r%d", i), "--reports-to", parent, "--json")
	}
	refuseWrite(t, path, "no path to steward", "team add detached --reports-to=steward",
		"add", "detached", "--reports-to", "assistant")
	refuseWrite(t, path, "does not exist", "team add missing --reports-to=steward",
		"add", "missing", "--reports-to", "unknown")
	refuseWrite(t, path, "cycle", "team set r1 --reports-to=steward",
		"set", "r1", "--reports-to", "r2")
	refuseWrite(t, path, "cycle", "team add self --reports-to=steward",
		"add", "self", "--reports-to", "self")
	refuseWrite(t, path, "depth 7", "team add too-deep --budget=2 --reports-to=steward",
		"add", "too-deep", "--reports-to", "r6", "--budget", "2")
	for _, verb := range []string{"add", "set", "rm"} {
		cause := "fixed seat"
		if verb == "add" {
			cause = "reserved"
		}
		refuseWrite(t, path, cause, "bashy team", verb, "steward")
	}
}

func TestHolderWritesCheckExistingGrafts(t *testing.T) {
	path := fixture(t)
	run(t, "add", "architect:791", "--reports-to", "steward")
	r, err := load(path)
	if err != nil {
		t.Fatal(err)
	}
	entry := r.Roles["architect:791"]
	entry.ReportsTo = "owner"
	r.Roles[entry.Label] = entry
	if err := save(path, r); err != nil {
		t.Fatal(err)
	}
	const fix = "bashy team set architect:791 --reports-to steward"
	refuseWrite(t, path, "no path to steward", fix, "assign", "assistant", "--to", "genie")
	refuseWrite(t, path, "no path to steward", fix, "vacate", "assistant")
	run(t, "set", entry.Label, "--reports-to", "steward")
	run(t, "assign", "assistant", "--to", "genie")
}

func TestAgentCanOnlyChangeItsReportingSubtree(t *testing.T) {
	path := fixture(t)
	run(t, "add", "architect:791", "--reports-to", "steward")
	run(t, "add", "sibling", "--reports-to", "steward")
	run(t, "assign", "architect:791", "--to", "worker-fixture", "--json")
	useAgent(t, "worker-fixture")
	run(t, "add", "reviewer:791", "--reports-to", "architect:791")
	refuseWrite(t, path, "outside its reporting subtree", "bashy mb send steward",
		"add", "above-me", "--reports-to", "steward")
	refuseWrite(t, path, "outside its reporting subtree", "bashy mb send steward",
		"set", "architect:791", "--reports-to", "sibling")
	refuseWrite(t, path, "outside its reporting subtree", "bashy mb send steward",
		"assign", "sibling", "--to", "worker-fixture")
	// An agent signal outranks a person principal under the one resolver
	// (Sprint 791): the caller is still worker-fixture, and still refused.
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/test-owner")
	refuseWrite(t, path, "outside its reporting subtree", "bashy mb send steward",
		"add", "above-me", "--reports-to", "steward")
}

func TestConductorAndGenieStewardAuthority(t *testing.T) {
	path := fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 791, Holder: "conductor-fixture", Liveness: role.LivenessLive},
			{Number: 794, Liveness: role.LivenessVacant},
		}, nil
	}
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "genie"}, steward.LivenessLive, nil
	}
	useAgent(t, "conductor-fixture")
	run(t, "add", "architect:791", "--reports-to", "conductor:791")
	refuseWrite(t, path, "outside its reporting subtree", "bashy mb send steward",
		"add", "architect:794", "--reports-to", "conductor:794")
	useAgent(t, "genie")
	run(t, "add", "architect:794", "--reports-to", "conductor:794")
	run(t, "assign", "assistant", "--to", "genie", "--json")
	out := run(t, "chain", "--from", "assistant")
	if !strings.Contains(out, "assistant: genie") {
		t.Fatalf("assistant holder missing: %s", out)
	}
}

func TestChainFollowsSprintDeputyAndShowsBudgetTotals(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 791, Epic: "team", Holder: "conductor-fixture", Liveness: role.LivenessLive}}, nil
	}
	const deputyID = "11111111-1111-4111-8111-111111111111"
	var vacant bool
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "genie"}, steward.LivenessLive, []steward.DeputyOccupancy{
			{Address: "deputy:epic:other", Holder: deputyID, Scope: steward.DeputyScope{Epic: "other"}},
			{Address: "deputy:epic:team", Holder: deputyID, Vacant: vacant, Scope: steward.DeputyScope{Epic: "Team"}},
		}
	}
	run(t, "add", "architect:791", "--reports-to", "conductor:791", "--budget", "3")
	run(t, "add", "reviewer:791", "--reports-to", "architect:791", "--budget", "5")
	run(t, "add", "unbudgeted", "--reports-to", "architect:791")
	run(t, "add", "host-role", "--reports-to", "steward", "--budget", "2")
	run(t, "assign", "assistant", "--to", "genie")
	checkChain := func(want []string, args ...string) {
		t.Helper()
		var path []Link
		out := run(t, append([]string{"chain", "--json"}, args...)...)
		if err := json.Unmarshal([]byte(out), &path); err != nil {
			t.Fatalf("chain JSON: %v: %s", err, out)
		}
		var got []string
		for _, link := range path {
			got = append(got, link.Label)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("chain = %v, want %v", got, want)
		}
	}
	checkChain([]string{"architect:791", "conductor:791", "deputy:epic:team", "steward", "assistant", "owner"},
		"--from", "Architect:791")
	vacant = true
	checkChain([]string{"architect:791", "conductor:791", "steward", "assistant", "owner"}, "--from", "architect:791")
	t.Setenv("WEAVE_STORY", "791/story-fixture")
	checkChain([]string{"conductor:791", "steward", "assistant", "owner"})

	run(t, "set", "architect:791", "--budget", "4", "--decides", "info,approval")
	out := run(t, "show", "--scope", "sprint:791", "--json")
	var show struct {
		Roles        []Link
		BudgetTotals map[string]int64 `json:"budget_totals"`
	}
	if err := json.Unmarshal([]byte(out), &show); err != nil {
		t.Fatal(err)
	}
	if len(show.Roles) != 4 || !reflect.DeepEqual(show.BudgetTotals, map[string]int64{"sprint:791": 9}) {
		t.Fatalf("scoped show = %s", out)
	}
	run(t, "rm", "architect:791", "--json")
	checkChain([]string{"reviewer:791", "conductor:791", "steward", "assistant", "owner"}, "--from", "reviewer:791")
}

func TestRoleMailWaitsForHolderAndSurvivesHandoff(t *testing.T) {
	fixture(t)
	const label = "architect:791"
	run(t, "add", label, "--reports-to", "steward")
	topic, ok := bus.ResolveRole(label)
	if !ok || !bus.IsRoleName(topic) {
		t.Fatalf("%s does not resolve to a role inbox: %q", label, topic)
	}
	run(t, "add", "architect_791", "--reports-to", "steward")
	if other, ok := bus.ResolveRole("architect_791"); !ok || other == topic {
		t.Fatalf("roles with different labels share an inbox: %q and %q", topic, other)
	}
	if _, ok := bus.RoleHolderFor(label); ok {
		t.Fatal("vacant role has a holder")
	}
	if _, err := bus.Send(bus.SendRequest{From: "test-owner", To: label, Body: "review pending"}); err != nil {
		t.Fatal(err)
	}
	check := func(holder string) {
		t.Helper()
		posts, err := bus.Posts()
		if err != nil {
			t.Fatal(err)
		}
		if len(posts) != 1 || posts[0].To != topic || posts[0].Seat != label {
			t.Fatalf("mail was not stored on the role: %+v", posts)
		}
		for _, reader := range []string{"first-holder", "next-holder", topic} {
			if got := len(bus.FilterPostsForReader(posts, reader)); (got == 1) != (reader == holder) {
				t.Fatalf("reader %q gets %d role posts with holder %q", reader, got, holder)
			}
		}
	}
	check("")
	run(t, "assign", label, "--to", "first-holder")
	check("first-holder")
	run(t, "vacate", label, "--json")
	check("")
	run(t, "assign", label, "--to", "next-holder")
	check("next-holder")
	if _, err := bus.SnapshotInbox(topic); err != nil {
		t.Fatal(err)
	}
	if sub, err := bus.LoadSubscription(topic); err != nil || sub.To != topic || sub.Since != 0 {
		t.Fatalf("role inbox subscription = %+v, %v", sub, err)
	}
	run(t, "set", label, "--expires", "2000-01-01T00:00:00Z")
	check("")
}

// The sprint board keeps a conductor seat for every sprint ever created. The
// unscoped show must not list hundreds of idle vacant seats, but a vacant seat
// that a custom role reports to, or one asked for by scope, stays visible.
func TestShowHidesIdleVacantConductorSeats(t *testing.T) {
	fixture(t)
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 1, Liveness: role.LivenessVacant},
			{Number: 2, Liveness: role.LivenessVacant},
			{Number: 3, Holder: "conductor-fixture", Liveness: role.LivenessLive},
		}, nil
	}
	hostSeats = func(time.Time) (bus.HostRole, steward.Liveness, []steward.DeputyOccupancy) {
		return bus.HostRole{Label: "steward", Holder: "genie"}, steward.LivenessLive, nil
	}
	run(t, "add", "architect:2", "--reports-to", "conductor:2")
	labels := func(args ...string) map[string]bool {
		t.Helper()
		var show struct{ Roles []Link }
		out := run(t, append([]string{"show", "--json"}, args...)...)
		if err := json.Unmarshal([]byte(out), &show); err != nil {
			t.Fatalf("show JSON: %v: %s", err, out)
		}
		got := map[string]bool{}
		for _, link := range show.Roles {
			got[link.Label] = true
		}
		return got
	}
	all := labels()
	if all["conductor:1"] || !all["conductor:2"] || !all["conductor:3"] || !all["architect:2"] {
		t.Fatalf("unscoped show = %v", all)
	}
	if !labels("--scope", "sprint:1")["conductor:1"] {
		t.Fatal("scoped show hid the vacant seat it was asked for")
	}
}

func TestAttendedTeamWrite(t *testing.T) {
	path := fixture(t)
	actor := caller{name: "operator", channel: "vendor"}
	change := mutation{verb: "add", role: Role{Label: "release-check"}, actor: actor, flags: newWriteCmd("add", new(bool)).Flags()}
	if err := change.flags.Set("reports-to", "steward"); err != nil {
		t.Fatal(err)
	}
	if _, err := update(path, func(r *roster, g graph) (mutation, error) { return change.apply(r, g) }); err != nil {
		t.Fatal(err)
	}
	r, err := load(path)
	if err != nil || r.LastChange == nil || *r.LastChange != (teamChange{"add", "release-check", "operator", "vendor"}) {
		t.Fatalf("wrong attribution: %+v %v", r.LastChange, err)
	}
	change.verb, change.role.Label = "assign", "owner"
	if err := change.authorizeHolderChange(nil, actor); err == nil {
		t.Fatal("assistant transferred owner seat")
	}
}
