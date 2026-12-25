package agentpool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/dispatch"
)

// An isolated test process is the only executable the fixture can start.
func TestFakePoolAgent(t *testing.T) {
	if os.Getenv("S870_FAKE_AGENT") != "yes" {
		return
	}
	time.Sleep(time.Minute)
}

type fakeBackend struct {
	procs      map[string]*exec.Cmd
	unhealthy  string
	started    int
	launchYolo bool
	onStop     func(Session) error
}

func (b *fakeBackend) Start(ctx context.Context, a dispatch.Agent) (Session, error) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestFakePoolAgent$")
	cmd.Env = append(os.Environ(), "S870_FAKE_AGENT=yes")
	if err := cmd.Start(); err != nil {
		return Session{}, err
	}
	b.started++
	b.launchYolo = Yolo(ctx)
	id := fmt.Sprintf("fake-%d", b.started)
	b.procs[id] = cmd
	return Session{ID: id, PID: cmd.Process.Pid, Agent: a}, nil
}
func (b *fakeBackend) Stop(_ context.Context, x Session) error {
	if b.onStop != nil {
		if err := b.onStop(x); err != nil {
			return err
		}
	}
	c := b.procs[x.ID]
	if c == nil {
		return errors.New("unexpected stop")
	}
	delete(b.procs, x.ID)
	_ = c.Process.Kill()
	_ = c.Wait()
	return nil
}
func (b *fakeBackend) Probe(_ context.Context, x Session) error {
	if x.ID == b.unhealthy {
		return errors.New("signed out")
	}
	return nil
}
func fixture(t *testing.T) (*Pool, *fakeBackend) {
	t.Helper()
	for _, key := range []string{"BASHY_UNATTENDED_AGENT", "WEAVE_ISSUE", "WEAVE_AGENT"} {
		t.Setenv(key, "")
	}
	original := stdinIsTerminal
	stdinIsTerminal = func() bool { return true }
	caller := proveCaller
	proveCaller = func() (bus.ProvenCaller, error) { return bus.ProvenCaller{Person: true}, nil }
	t.Cleanup(func() { stdinIsTerminal, proveCaller = original, caller })
	b := &fakeBackend{procs: map[string]*exec.Cmd{}}
	t.Cleanup(func() {
		for id := range b.procs {
			_ = b.Stop(context.Background(), Session{ID: id})
		}
	})
	zero := 0.
	p := &Pool{Dir: t.TempDir(), Backend: b, Host: Host{MemoryBytes: 8 << 30, DiskBytes: 8 << 30, CPU: 4, Measured: true}, Agents: []dispatch.Agent{
		{Name: "ada", Tool: "alpha", Band: 4}, {Name: "bob", Tool: "beta", Band: 3, Quota: dispatch.Reading{Headroom: &zero}}, {Name: "not-enabled", Tool: "gamma", Band: 5},
	}}
	// Service settings: the built-in default keeps no warm instance.
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"min":1,"max":2},"beta":{"min":1,"max":2}}}`)
	return p, b
}
func settings(t *testing.T, p *Pool, config string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(p.Dir, "settings.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestPoolLifecycle(t *testing.T) {
	p, b := fixture(t)
	ctx := t.Context()
	s, err := p.Reconcile(ctx)
	if err != nil || len(s.Sessions) != 1 || s.Sessions[0].Agent.Name != "ada" || s.Vendors["alpha"] != (Bounds{Min: 1, Max: 2}) {
		t.Fatalf("service bounds and quota %+v %v", s, err)
	}
	first := s.Sessions[0].ID
	b.unhealthy = first
	s, err = p.Reconcile(ctx)
	if err != nil || len(s.Sessions) != 1 || s.Sessions[0].ID == first || b.procs[first] != nil || !strings.Contains(fmt.Sprint(s.Venue), "signed out") {
		t.Fatalf("replace unhealthy %+v %v", s, err)
	}
	second := s.Sessions[0].ID
	_, err = p.update(ctx, func(s *Status) error { s.Sessions[0].Lease = "run"; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Release(ctx, "run"); err != nil {
		t.Fatal(err)
	}
	if b.procs[second] != nil || len(b.procs) != 1 || b.started != 3 {
		t.Fatalf("recycled %+v", b)
	}
}

// With no bounds configured nothing is kept warm: a lease starts one instance
// on demand and release leaves none behind.
func TestPoolDefaultOnDemand(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"]}`)
	ctx := t.Context()
	s, err := p.Reconcile(ctx)
	if err != nil || len(s.Sessions) != 0 || b.started != 0 || s.Vendors["alpha"] != (Bounds{Min: 0, Max: 1}) {
		t.Fatalf("default must not prewarm %+v %v", s, err)
	}
	x, err := p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "worker"})
	if err != nil || x.Agent.Name != "ada" || b.started != 1 || len(b.procs) != 1 {
		t.Fatalf("lease on demand %+v %v", x, err)
	}
	if _, err = p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "worker"}); err == nil {
		t.Fatal("default max of one allowed a second instance")
	}
	if err = p.Release(ctx, x.Lease); err != nil || len(b.procs) != 0 || b.started != 1 {
		t.Fatalf("release must leave no warm instance %+v %v", b, err)
	}
}

// S878.1: a handback runs inside the leased session, so Stop ends the caller.
// The release must already be on disk when Stop runs, and a failed Stop must
// leave the lease recorded.
func TestPoolReleasePersistsBeforeStop(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"]}`)
	ctx := t.Context()
	x, err := p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "manager"})
	if err != nil {
		t.Fatal(err)
	}
	b.onStop = func(Session) error { return errors.New("stop refused") }
	if err = p.Release(ctx, x.Lease); err == nil {
		t.Fatal("failed stop reported success")
	}
	if s, _ := p.load(); len(s.Sessions) != 1 || s.Sessions[0].Lease != x.Lease {
		t.Fatalf("failed stop must keep the lease %+v", s.Sessions)
	}
	var onDisk []Session
	b.onStop = func(Session) error {
		s, err := p.load()
		onDisk = s.Sessions
		return err
	}
	if err = p.Release(ctx, x.Lease); err != nil {
		t.Fatal(err)
	}
	if onDisk == nil || len(onDisk) != 0 {
		t.Fatalf("lease still recorded when Stop ran: %+v", onDisk)
	}
	b.onStop = nil
	if _, err = p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "manager"}); err != nil {
		t.Fatalf("next lease at max 1: %v", err)
	}
}
func TestPoolCaps(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"],"vendors":{"alpha":{"min":2,"max":2}}}`)
	ctx := t.Context()
	s, err := p.Reconcile(ctx)
	if err != nil || len(b.procs) != 2 || len(p.candidates(&s)) != 0 {
		t.Fatalf("vendor cap %+v %v", s, err)
	}
	settings(t, p, `{"bindings":["ada"],"total":1,"vendors":{"alpha":{"min":2,"max":2}}}`)
	s, err = p.Reconcile(ctx)
	if err != nil || len(s.Sessions) != 1 {
		t.Fatalf("total cap %+v %v", s, err)
	}
	for i, host := range []Host{{Measured: true, CPU: 4, DiskBytes: 8 << 30}, {Measured: true, CPU: 4, MemoryBytes: 8 << 30}, {Measured: true, MemoryBytes: 8 << 30, DiskBytes: 8 << 30}} {
		p.Host = host
		s, err = p.Reconcile(ctx)
		if err != nil || len(s.Sessions) != 0 || len(b.procs) != 0 || s.Total != 0 {
			t.Fatalf("pressure %+v %v", s, err)
		}
		want := []string{"memory 0 bytes available, 536870912 per seat", "disk 0 bytes available, 268435456 per seat", "CPU 0 cores available, 0.25 per seat"}
		if s.Pressure != "limited by "+want[i] {
			t.Errorf("pressure %q, want %q", s.Pressure, want[i])
		}
	}
}
func TestPoolYoloHelp(t *testing.T) {
	cmd := NewCommand(nil)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--yolo", `"yolo": true`, "fleet/pool/settings.json"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in help: %s", want, out.String())
		}
	}
}

func TestPoolStatusReadOnly(t *testing.T) {
	p, b := fixture(t)
	run := func(argv ...string) Status {
		cmd := NewCommand(func(context.Context) (*Pool, error) { return p, nil })
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(argv)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		var s Status
		if err := json.Unmarshal(out.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := run("status", "--json"); len(s.Sessions) != 0 || b.started != 0 {
		t.Fatal(s)
	}
	run("reconcile", "--json")
	if s := run("status", "--json"); len(s.Sessions) != 1 || s.Sessions[0].State != "idle" || s.Sessions[0].Agent.Band != 4 || b.started != 1 {
		t.Fatal(s)
	}
}

// A shared account's worker allowance cannot be spent once per tool.
func TestPoolSharedQuotaAndPartialOverrides(t *testing.T) {
	p, b := fixture(t)
	workers := 1
	for i := range p.Agents {
		p.Agents[i].Quota = dispatch.Reading{Account: "shared", SuggestedWorkers: &workers}
	}
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"min":1},"beta":{"max":3}}}`)
	s, err := p.Reconcile(t.Context())
	if err != nil || len(b.procs) != 1 || s.Vendors["alpha"].Max != 1 || s.Vendors["beta"].Min != 0 {
		t.Fatalf("shared quota %+v %v", s, err)
	}
	workers = 0
	s, err = p.Reconcile(t.Context())
	if err != nil || len(b.procs) != 0 || s.Vendors["alpha"].Min != 0 || s.Vendors["beta"].Max != 0 {
		t.Fatalf("depleted %+v %v", s, err)
	}
}

type goneBackend struct {
	*fakeBackend
	gone string
}

func (b goneBackend) Gone(x Session) bool { return x.ID == b.gone }

// A leased session whose holder exited is dropped, so the vendor is not held
// at its max by a lease nobody can hand back.
func TestPoolDropsDeadLease(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"]}`)
	g := &goneBackend{fakeBackend: b}
	p.Backend = g
	ctx := t.Context()
	x, err := p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := p.Reconcile(ctx); err != nil || len(s.Sessions) != 1 || s.Sessions[0].State != "leased" {
		t.Fatalf("live lease must stay %+v %v", s, err)
	}
	g.gone = x.ID
	s, err := p.Reconcile(ctx)
	if err != nil || len(s.Sessions) != 0 || len(b.procs) != 0 || !strings.Contains(s.Venue[x.ID], "dropped") {
		t.Fatalf("dead lease must be dropped %+v %v", s, err)
	}
	if _, err = p.Lease(ctx, Request{Band: 4, Repo: "repo", Role: "worker"}); err != nil {
		t.Fatalf("capacity not returned: %v", err)
	}
}

func TestPoolLeaseSurvivesPressure(t *testing.T) {
	p, b := fixture(t)
	ctx := t.Context()
	s, err := p.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := s.Sessions[0].ID
	if _, err = p.update(ctx, func(s *Status) error { s.Sessions[0].Lease = "active"; return nil }); err != nil {
		t.Fatal(err)
	}
	p.Limits.HostBlocked = "pressure"
	b.unhealthy = id
	s, err = p.Reconcile(ctx)
	if err != nil || s.Total != 0 || len(b.procs) != 1 || s.Sessions[0].State != "leased" || s.Sessions[0].ID != id {
		t.Fatalf("must not evict leased session %+v %v", s, err)
	}
	if err = p.Release(ctx, "active"); err != nil || len(b.procs) != 0 {
		t.Fatalf("pressure release %+v %v", b, err)
	}
}
