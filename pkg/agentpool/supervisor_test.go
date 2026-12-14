package agentpool

import "testing"

func TestSupervisorPerItem(t *testing.T) {
	p, _ := fixture(t)
	r := Request{Role: "supervisor", Repo: "sample", Band: 4, Item: "a"}
	if _, err := p.Lease(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Lease(t.Context(), r); err == nil {
		t.Fatal("duplicate supervisor")
	}
	r.Item += "a"
	if _, err := p.Lease(t.Context(), r); err == nil {
		t.Fatal("starved manager")
	}
	r.Role = "manager"
	if _, err := p.Lease(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	r.Item += "a"
	if _, err := p.Lease(t.Context(), r); err == nil {
		t.Fatal("vendor cap bypassed")
	}
}
