package agentpool

import (
	"context"
	"strings"
	"sync"
	"testing"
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
	var wg sync.WaitGroup
	ch := make(chan Session, 2)
	for range 2 {
		wg.Go(func() {
			if x, e := p.Lease(ctx, req); e == nil {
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
