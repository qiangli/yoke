package agentpool

import (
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
