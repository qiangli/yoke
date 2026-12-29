package agentpool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
)

func memberFixture(t *testing.T) (*Pool, *fakeBackend) {
	t.Helper()
	p, b := fixture(t)
	p.Agents = []dispatch.Agent{
		{Name: "alpha-one", MemberID: "m-1", Nick: "Ada", Tool: "alpha", Band: 4},
		{Name: "beta-one", MemberID: "m-2", Nick: "Bob", Tool: "beta", Band: 3},
		{Name: "beta-two", MemberID: "m-3", Nick: "bob", Tool: "beta", Band: 3},
	}
	settings(t, p, `{"bindings":["alpha-one","beta-one"],"vendors":{"alpha":{"max":2},"beta":{"max":2}}}`)
	return p, b
}

func pool(t *testing.T, p *Pool, args ...string) (string, error) {
	t.Helper()
	cmd := NewCommand(func(context.Context) (*Pool, error) { return p, nil })
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}

func refused(t *testing.T, err error, want ...string) {
	t.Helper()
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("error %v lacks %q", err, w)
		}
	}
}

func TestLeaseMemberByName(t *testing.T) {
	p, _ := memberFixture(t)
	for _, name := range []string{"alpha-one", "ADA", "m-1"} {
		s, err := p.Lease(t.Context(), Request{Member: name, Repo: "app", Role: "worker"})
		if err != nil || s.Agent.MemberID != "m-1" || s.Request.Member != "m-1" {
			t.Fatalf("%s: %+v %v", name, s, err)
		}
		if err := p.Release(t.Context(), s.Lease); err != nil {
			t.Fatal(err)
		}
	}
	_, err := p.Lease(t.Context(), Request{Member: "Bob", Repo: "app", Role: "worker"})
	refused(t, err, "beta-one", "beta-two")
	_, err = p.Lease(t.Context(), Request{Member: "nobody", Repo: "app", Role: "worker"})
	refused(t, err, "bashy agent roster")

	// Enabling takes the same names, and saves the canonical one once.
	for _, name := range []string{"Ada", "m-1", "beta-two"} {
		if _, err := pool(t, p, "bind", name); err != nil {
			t.Fatalf("bind %s: %v", name, err)
		}
	}
	_, err = pool(t, p, "bind", "Bob")
	refused(t, err, "beta-one", "beta-two")
	s, err := p.load()
	if got := strings.Join(s.settings.Bindings, " "); err != nil || got != "alpha-one beta-one beta-two" {
		t.Fatal(got, err)
	}
}

func TestLeaseMemberOnce(t *testing.T) {
	p, _ := memberFixture(t)
	byName := Request{Member: "Ada", Repo: "app", Role: "worker"}
	first, err := p.Lease(t.Context(), byName)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Lease(t.Context(), byName)
	refused(t, err, first.ID, "bashy fleet pool release")
	if strings.Contains(err.Error(), first.Lease) {
		t.Fatal("the refusal reveals the lease")
	}
	other, err := p.Lease(t.Context(), Request{Band: 4, Repo: "app", Role: "worker"})
	if err != nil || other.ID == first.ID {
		t.Fatalf("band lease beside a member: %+v %v", other, err)
	}
	for _, lease := range []string{first.Lease, other.Lease} {
		if err := p.Release(t.Context(), lease); err != nil {
			t.Fatal(err)
		}
	}
	again, err := p.Lease(t.Context(), byName)
	if err != nil || again.ID == first.ID || again.Agent.MemberID != first.Agent.MemberID {
		t.Fatalf("after release: %+v %v", again, err)
	}
}

func TestLeaseMemberNotEnabled(t *testing.T) {
	p, b := memberFixture(t)
	_, err := p.Lease(t.Context(), Request{Member: "beta-two", Repo: "app", Role: "worker"})
	refused(t, err, "bashy fleet pool bind beta-two")
	if b.started != 0 {
		t.Fatal("a refused lease started a session")
	}
}

func TestLeaseUnattendedRefused(t *testing.T) {
	p, b := memberFixture(t)
	t.Setenv("BASHY_UNATTENDED_AGENT", "1")
	path := filepath.Join(p.Dir, "settings.json")
	before, _ := os.ReadFile(path)
	for _, args := range [][]string{{"lease", "--member", "Ada"}, {"lease", "--band", "L4"}} {
		_, err := pool(t, p, args...)
		refused(t, err, "unattended", "--yolo")
	}
	if b.started != 0 {
		t.Fatal("started a session that would wait at a prompt")
	}
	if _, err := pool(t, p, "lease", "--member", "Ada", "--yolo"); err != nil || !b.launchYolo {
		t.Fatalf("settled approvals: %v, yolo %v", err, b.launchYolo)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatalf("leasing changed the settings: %s", after)
	}
}

func TestLeaseCommand(t *testing.T) {
	p, b := memberFixture(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"lease"}, "one of --member"},
		{[]string{"lease", "--member", "Ada", "--band", "L4"}, "one of --member"},
		{[]string{"lease", "--member", "Ada", "--role", "supervisor"}, "worker or manager"},
		{[]string{"lease", "--member", "Ada", "--vendor", "alpha"}, "--vendor"},
		{[]string{"lease", "--band", "L9"}, "--band L4"},
		{[]string{"release", "token"}, "never goes on the command line"},
		{[]string{"release"}, "--lease-file"},
		{[]string{"release", "--lease-file", filepath.Join(p.Dir, "none")}, "bashy fleet pool status"},
	} {
		_, err := pool(t, p, tc.args...)
		refused(t, err, tc.want)
	}
	if b.started != 0 {
		t.Fatal("a usage error started a session")
	}
	out, err := pool(t, p, "lease", "--member", "Ada", "--role", "manager", "--json")
	var s Session
	if err != nil || json.Unmarshal([]byte(out), &s) != nil || s.Lease == "" || s.Request.Role != "manager" || s.Request.Repo == "" {
		t.Fatalf("lease --json: %s %v", out, err)
	}
	file := p.leaseFile(s.ID)
	if st, err := os.Stat(file); err != nil || !strings.Contains(out, "lease_file") || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("lease file: %v %v", st, err)
	}
	out, err = pool(t, p, "release", "--lease-file", file, "--json")
	if err != nil || !strings.Contains(out, s.ID) || b.procs[s.ID] != nil {
		t.Fatalf("release: %s %v", out, err)
	}
	if _, err = pool(t, p, "release", "--lease-file", file); err == nil {
		t.Fatal("released twice")
	}
	out, err = pool(t, p, "lease", "--member", "Ada")
	kept, _ := p.Sessions()
	if err != nil || len(kept) != 1 || strings.Contains(out, kept[0].Lease) || !strings.Contains(out, "--lease-file") {
		t.Fatalf("plain lease: %s %v", out, err)
	}
}

func TestStatusHidesLeaseTokens(t *testing.T) {
	p, _ := memberFixture(t)
	s, err := p.Lease(t.Context(), Request{Member: "Ada", Repo: "app", Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status"}, {"status", "--json"}} {
		out, err := pool(t, p, args...)
		if err != nil || strings.Contains(out, s.Lease) || !strings.Contains(out, "leased") || !strings.Contains(out, "worker") {
			t.Fatalf("%v: %s %v", args, out, err)
		}
	}
	if kept, _ := p.Sessions(); len(kept) != 1 || kept[0].Lease != s.Lease {
		t.Fatalf("inventory lost the lease: %+v", kept)
	}
}

func TestLeaseRoleBelowCaller(t *testing.T) {
	oldRank, oldLapsed := SeatRank, LapsedSeat
	t.Cleanup(func() { SeatRank, LapsedSeat = oldRank, oldLapsed })
	SeatRank = func(names []string) string {
		return map[string]string{"steward-1": "host", "manager-1": "manager"}[names[0]]
	}
	LapsedSeat = func(names []string) (string, string) {
		if names[0] == "manager-2" {
			return "conductor:7", "bashy sprint take 7 --owner boss"
		}
		return "", ""
	}
	for _, tc := range []struct {
		caller, role, refusal string
	}{
		{"steward-1", "manager", ""},
		{"manager-1", "worker", ""},
		{"manager-1", "manager", "bashy sprint handoff"},
		{"manager-2", "worker", "conductor:7 has lapsed; take it again with bashy sprint take 7 --owner boss"},
		{"worker-1", "worker", "ask your manager"},
		{"worker-1", "manager", "ask your manager"},
		{"", "worker", "refused"},
	} {
		p, b := memberFixture(t)
		proveCaller = func() (bus.ProvenCaller, error) {
			if tc.caller == "" {
				return bus.ProvenCaller{}, errors.New("cannot be proven")
			}
			return bus.ProvenCaller{Session: tc.caller}, nil
		}
		_, err := pool(t, p, "lease", "--member", "Ada", "--role", tc.role)
		if tc.refusal == "" {
			if err != nil {
				t.Errorf("%s leasing a %s: %v", tc.caller, tc.role, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.refusal) || b.started != 0 {
			t.Errorf("%q leasing a %s: %v, %d started", tc.caller, tc.role, err, b.started)
		}
	}
}

// A leased worker has the role of its lease, seat or not.
func TestLeaseRankFromLease(t *testing.T) {
	p, _ := memberFixture(t)
	s, err := p.Lease(t.Context(), Request{Member: "Ada", Role: "manager", Repo: "app"})
	if err != nil {
		t.Fatal(err)
	}
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: s.ID}, nil }
	if err := p.mayLease("worker"); err != nil {
		t.Fatal(err)
	}
	if err := p.mayLease("manager"); err == nil {
		t.Fatal("a leased manager leased another")
	}
}

func TestLeaseEndsWithHolder(t *testing.T) {
	live := map[string]bool{"manager-1": true}
	old := holderLive
	t.Cleanup(func() { holderLive = old })
	holderLive = func(id, start string) bool { return start == "t1" && live[id] }
	lease := func(t *testing.T, r Request) (*Pool, *fakeBackend, Session) {
		p, b := memberFixture(t)
		home := t.TempDir()
		t.Setenv("BASHY_HOME", home)
		p.Dir = filepath.Join(home, "fleet", "pool")
		if err := os.MkdirAll(p.Dir, 0o700); err != nil {
			t.Fatal(err)
		}
		settings(t, p, `{"bindings":["alpha-one"],"vendors":{"alpha":{"max":2}}}`)
		proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Session: "manager-1", Start: "t1"}, nil }
		r.Member, r.Role, r.Repo = "Ada", "worker", "app"
		s, err := p.Lease(t.Context(), r)
		if err != nil || s.Holder != "manager-1" {
			t.Fatalf("lease: %v, holder %q", err, s.Holder)
		}
		return p, b, s
	}
	ended := func(t *testing.T, p *Pool, b *fakeBackend, s Session) {
		t.Helper()
		if HoldsLease(s.ID, "manager-1", "t1") {
			t.Fatal("an ended lease still lets its holder steer")
		}
		st, err := p.Reconcile(t.Context())
		if err != nil || b.procs[s.ID] != nil || len(st.Sessions) != 0 {
			t.Fatalf("the orphan still runs: %+v %v", st.Sessions, err)
		}
		if out, _ := pool(t, p, "status", "--json"); strings.Contains(out, s.Lease) {
			t.Fatalf("status shows the ended token: %s", out)
		}
		file := filepath.Join(t.TempDir(), "old")
		if err := os.WriteFile(file, []byte(s.Lease), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := pool(t, p, "release", "--lease-file", file); err == nil {
			t.Fatal("an old token released something")
		}
	}
	t.Run("holder exits", func(t *testing.T) {
		p, b, s := lease(t, Request{For: time.Hour})
		if !HoldsLease(s.ID, "manager-1", "t1") || HoldsLease(s.ID, "manager-1", "t2") {
			t.Fatal("a live lease belongs to its holder, and to no later session of that name")
		}
		live["manager-1"] = false
		defer func() { live["manager-1"] = true }()
		ended(t, p, b, s)
	})
	t.Run("time limit", func(t *testing.T) {
		p, b, s := lease(t, Request{For: time.Nanosecond})
		ended(t, p, b, s)
	})
	t.Run("a sprint's lease outlives its starter", func(t *testing.T) {
		p, b, s := lease(t, Request{Sprint: 7})
		live["manager-1"] = false
		defer func() { live["manager-1"] = true }()
		if st, err := p.Reconcile(t.Context()); err != nil || b.procs[s.ID] == nil || len(st.Sessions) != 1 {
			t.Fatalf("the sprint lost its seat: %+v %v", st, err)
		}
	})
}

func TestTodayLease(t *testing.T) {
	p, _ := memberFixture(t)
	t.Setenv("BASHY_UNATTENDED_AGENT", "1")
	r := Request{Role: "worker", Repo: "app", Member: "alpha-one", Task: "review"}
	if _, err := p.Lease(t.Context(), r); err == nil {
		t.Fatal("normal unattended lease allowed")
	}
	for _, enabled := range []bool{false, true} {
		x, err := p.LeaseForOwner(t.Context(), r, enabled)
		if err != nil || x.Yolo != enabled || !x.Request.Today {
			t.Fatal(x, err)
		}
		if err := p.Release(t.Context(), x.Lease); err != nil {
			t.Fatal(err)
		}
	}
}

// A restart of the computer ends sessions without handing their leases back.
// The owner's next start of that member replaces such a session; a session
// that still runs keeps refusing a second one.
func TestTodayLeaseReplacesEndedSession(t *testing.T) {
	p, b := memberFixture(t)
	r := Request{Role: "worker", Repo: "app", Member: "alpha-one", Task: "review"}
	old, err := p.LeaseForOwner(t.Context(), r, false)
	if err != nil {
		t.Fatal(err)
	}
	p.Backend = goneBackend{b, "another"}
	if _, err := p.LeaseForOwner(t.Context(), r, false); err == nil || !strings.Contains(err.Error(), "already leased") {
		t.Fatalf("a running session was replaced: %v", err)
	}
	p.Backend = goneBackend{b, old.ID}
	next, err := p.LeaseForOwner(t.Context(), r, false)
	if err != nil || next.ID == old.ID || next.Lease == old.Lease {
		t.Fatalf("ended session still blocks a start: %+v %v", next, err)
	}
	if all, err := p.Sessions(); err != nil || len(all) != 1 || all[0].ID != next.ID {
		t.Fatalf("sessions = %+v %v", all, err)
	}
}

func TestTodayAmbiguity(t *testing.T) {
	x := Session{ID: "a", Lease: "held", Agent: dispatch.Agent{Name: "alpha"}, Request: &Request{Today: true}}
	y := x
	y.ID = "b"
	if _, err := TodaySessions([]Session{x, y}); err == nil {
		t.Fatal("ambiguous sessions")
	}
}
