package agentpool

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/teamrun"
	"github.com/spf13/cobra"
	"time"
)

func TestPoolExclusiveLease(t *testing.T) {
	p, _ := fixture(t)
	p.Agents[1].Quota.Headroom = nil
	p.Agents[1].Band = 4
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"max":1},"beta":{"max":1}}}`)
	ctx := t.Context()
	req := Request{Band: 4, Vendor: "beta", Repo: "app", Role: "worker"}
	s, err := p.Lease(ctx, req)
	if err != nil || s.Agent.Name != "bob" || s.Lease == "" {
		t.Fatal(s, err)
	}
	if _, err := p.Lease(ctx, Request{Band: 5, Role: "manager", Repo: "app"}); err == nil || !strings.Contains(err.Error(), "bashy fleet pool status") {
		t.Fatal(err)
	}
	if other, err := p.Lease(ctx, req); err == nil {
		t.Fatalf("explicit vendor beta leased another vendor %+v", other)
	}
	anyVendor := Request{Band: 4, Repo: "app", Role: "worker"}
	var wg sync.WaitGroup
	ch := make(chan Session, 2)
	for range 2 {
		wg.Go(func() {
			if x, e := p.Lease(ctx, anyVendor); e == nil {
				ch <- x
			}
		})
	}
	wg.Wait()
	close(ch)
	if len(ch) != 1 {
		t.Fatalf("got %d extra leases", len(ch))
	}
	if x := <-ch; x.ID == s.ID || x.Lease == s.Lease || x.Agent.Name != "ada" {
		t.Fatal(x)
	}
	if err := p.Release(ctx, s.Lease); err != nil {
		t.Fatal(err)
	}
	again, err := p.Lease(ctx, req)
	if err != nil || again.ID == s.ID {
		t.Fatal(again, err)
	}
}

func TestPoolBind(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"],"total":1,"vendors":{"alpha":{"min":0}}}`)
	bind := func(name string) error {
		cmd := NewCommand(func(context.Context) (*Pool, error) { return p, nil })
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs([]string{"bind", name})
		return cmd.Execute()
	}
	if bind("absent") == nil {
		t.Fatal("bound unknown agent")
	}
	for range 2 {
		if err := bind("not-enabled"); err != nil {
			t.Fatal(err)
		}
	}
	s, err := p.load()
	if err != nil || len(s.settings.Bindings) != 2 || len(s.enabled) != 2 || s.Total != 1 || s.Vendors["alpha"].Min != 0 || b.started != 0 {
		t.Fatal(s, err, b.started)
	}
}

func TestTriageLease(t *testing.T) {
	p, _ := fixture(t)
	p.Agents[0].Band = 2
	p.Agents[1].Quota.Headroom = nil
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"min":1}}}`)
	r := Request{Role: "triage", Band: 1, Repo: "queue", AvoidTools: []string{"alpha"}}
	s, err := p.Lease(t.Context(), r)
	if err != nil || s.Agent.Name != "bob" {
		t.Fatal(s, err)
	}
	if err := p.Release(t.Context(), s.Lease); err != nil {
		t.Fatal(err)
	}
	p.Agents[1].Band = 4
	s, err = p.Lease(t.Context(), r)
	if err != nil || s.Agent.Name != "ada" {
		t.Fatal(s, err)
	}
}

func TestPoolLeaseApprovalPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, marker, issue, agent, flag    string
		terminal, setting, refuse, wantYolo bool
	}{
		{name: "agent marker", marker: "yes", terminal: true, refuse: true},
		{name: "weave worker", issue: "7", agent: "worker", terminal: true, refuse: true},
		{name: "piped stdin", refuse: true},
		{name: "explicit false overrides settings", setting: true, flag: "false", refuse: true},
		{name: "unattended flag", flag: "true", wantYolo: true},
		{name: "unattended settings", setting: true, wantYolo: true},
		{name: "interactive", terminal: true, marker: " Off ", issue: "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, b := fixture(t)
			settings(t, p, fmt.Sprintf(`{"bindings":["ada"],"yolo":%t,"vendors":{"alpha":{"min":1}}}`, tc.setting))
			t.Setenv("BASHY_UNATTENDED_AGENT", tc.marker)
			t.Setenv("WEAVE_ISSUE", tc.issue)
			t.Setenv("WEAVE_AGENT", tc.agent)
			stdinIsTerminal = func() bool { return tc.terminal }
			cmd := &cobra.Command{}
			cmd.SetContext(t.Context())
			cmd.Flags().Bool("yolo", false, "")
			if tc.flag != "" {
				if err := cmd.Flags().Set("yolo", tc.flag); err != nil {
					t.Fatal(err)
				}
			}
			x, err := p.Lease(WithYoloFlag(cmd), Request{Band: 4, Repo: "repo", Role: "manager"})
			seats, readErr := p.Sessions()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), "unattended") || !strings.Contains(err.Error(), "--yolo") || !strings.Contains(err.Error(), filepath.Join(p.Dir, "settings.json")) || b.started != 0 || len(seats) != 0 {
					t.Fatalf("expected refusal before launch, got %v, starts %d, seats %+v", err, b.started, seats)
				}
				return
			}
			if err != nil || b.started != 1 || b.launchYolo != tc.wantYolo || x.Yolo != tc.wantYolo || x.Lease == "" || x.LeasedAt.IsZero() || len(seats) != 1 || !seats[0].LeasedAt.Equal(x.LeasedAt) {
				t.Fatalf("lease %+v, error %v, launch yolo %t, seats %+v", x, err, b.launchYolo, seats)
			}
		})
	}
}

func TestPoolVendorWithoutEnabledBindingRefuses(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"],"yolo":true,"vendors":{"alpha":{"min":0,"max":2}}}`)
	ctx := t.Context()

	// Active catalog binding exists for gamma ("not-enabled"), but is not enabled in pool settings.
	got, err := p.Lease(ctx, Request{Band: 4, Vendor: "gamma", Repo: "app", Role: "manager"})
	if err == nil {
		t.Fatalf("expected refusal for unbound vendor gamma, leased %+v", got)
	}
	for _, want := range []string{`no enabled pool binding for vendor "gamma"`, "bashy fleet pool bind not-enabled"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if b.started != 0 {
		t.Fatalf("started %d processes on refused vendor lease", b.started)
	}

	// Unknown or inactive vendor on this host names agent list + fleet pool bind.
	got, err = p.Lease(ctx, Request{Band: 4, Vendor: "zcode", Repo: "app", Role: "manager"})
	if err == nil {
		t.Fatalf("expected refusal for inactive/unbound vendor zcode, leased %+v", got)
	}
	for _, want := range []string{`no enabled pool binding for vendor "zcode"`, "bashy agent list", "bashy fleet pool bind"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("missing %q in %v", want, err)
		}
	}
	if b.started != 0 {
		t.Fatalf("started %d processes on refused vendor lease", b.started)
	}

	// Triage multi-pass AvoidTools fallback must also never cross an explicit Vendor boundary.
	p.Agents[0].Band = 2
	got, err = p.Lease(ctx, Request{Band: 1, Vendor: "gamma", Repo: "app", Role: "triage", AvoidTools: []string{"alpha"}})
	if err == nil {
		t.Fatalf("expected refusal for unbound triage vendor gamma, leased %+v", got)
	}
	if b.started != 0 {
		t.Fatalf("started %d processes on refused triage vendor lease", b.started)
	}
}

func TestNamedWorkerWaitsForManager(t *testing.T) {
	p, _ := fixture(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"max":1},"beta":{"max":1}}}`)
	old := role.SprintSeats
	defer func() { role.SprintSeats = old }()
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 9, Open: true, Holder: "ada"}}, nil
	}
	req := Request{Member: "bob", Repo: "app", Role: "worker", Sprint: 9}
	p.Agents[1].Quota.Headroom = nil
	p.Agents[1].Band = 4
	a := teamrun.Agent{Name: "ada", ID: "a", Kind: "foreman", State: teamrun.Ended, Workers: []teamrun.WorkerRef{{Name: "bob"}}}
	_, e := teamrun.Update(func(s *teamrun.State) error {
		s.Named = &teamrun.State{Scoped: true, State: teamrun.Stopped, Agents: []teamrun.Agent{a}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := p.Lease(t.Context(), req); e == nil || !strings.Contains(e.Error(), "waiting for its manager") {
		t.Fatal(e)
	}
	if e := teamrun.NamedReturn(a, "back"); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Lease(t.Context(), req); e != nil {
		t.Fatal(e)
	}
}

func TestNamedWorkerHandoff(t *testing.T) {
	for _, kind := range []string{"other", "handoff", "removed"} {
		t.Run(kind, func(t *testing.T) {
			p, _ := fixture(t)
			t.Setenv("BASHY_HOME", t.TempDir())
			settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"max":1},"beta":{"max":1}}}`)
			p.Agents[1].Quota.Headroom = nil
			p.Agents[1].Band = 4
			old := role.SprintSeats
			defer func() { role.SprintSeats = old }()
			holder := "ada"
			role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
				return []role.SprintSeat{{Number: 9, Open: true, Holder: holder}, {Number: 10, Open: true, Holder: "other"}}, nil
			}
			a := teamrun.Agent{Name: "ada", ID: "a", Kind: "foreman", State: teamrun.Ended, Workers: []teamrun.WorkerRef{{Name: "bob"}}}
			if _, e := teamrun.Update(func(s *teamrun.State) error {
				s.Named = &teamrun.State{Scoped: true, State: teamrun.Stopped, Agents: []teamrun.Agent{a}}
				return nil
			}); e != nil {
				t.Fatal(e)
			}
			req := Request{Member: "bob", Repo: "app", Role: "worker", Sprint: 9}
			if _, e := p.Lease(t.Context(), req); e == nil || !strings.Contains(e.Error(), "waiting for its manager") {
				t.Fatal(e)
			}
			switch kind {
			case "other":
				req.Sprint = 10
			case "handoff":
				holder = "new"
			case "removed":
				settings(t, p, `{"bindings":["bob"],"vendors":{"beta":{"max":1}}}`)
			}
			if _, e := p.Lease(t.Context(), req); e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestNamedPauseLease(t *testing.T) {
	p, _ := fixture(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	settings(t, p, `{"bindings":["ada","bob"],"vendors":{"alpha":{"max":1},"beta":{"max":1}}}`)
	p.Agents[1].Quota.Headroom = nil
	p.Agents[1].Band = 4
	req := Request{Member: "bob", Repo: "app", Role: "worker", Sprint: 9}
	_, e := teamrun.Update(func(s *teamrun.State) error {
		s.Pauses = map[string]teamrun.PauseRequest{"session": {Name: "bob", ID: "session"}}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e := p.Lease(t.Context(), req); e == nil {
		t.Fatal("paused binding took a lease")
	}
	if _, e := teamrun.Update(func(s *teamrun.State) error { s.Pauses = nil; return nil }); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Lease(t.Context(), req); e != nil {
		t.Fatal(e)
	}
}
