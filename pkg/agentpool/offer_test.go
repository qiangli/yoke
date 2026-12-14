package agentpool

import (
	"github.com/qiangli/yoke/pkg/social/card"
	"testing"
)

func TestCircleSpare(t *testing.T) {
	p, b := fixture(t)
	settings(t, p, `{"bindings":["ada"],"total":1}`)
	entry := card.AgentEntry{Name: "agent:ada", Skills: []card.Skill{{Sentence: "bashy sprint show"}}, Terms: &card.Terms{Autonomous: "read", Approval: "writes", Response: "branch"}}
	offers := func(member, share bool) []Offer {
		got, err := p.Offers(member, share, card.Card{Agents: []card.AgentEntry{entry}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if len(offers(false, true))+len(offers(true, false)) != 0 {
		t.Fatal("private capacity leaked")
	}
	if got := offers(true, true); len(got) != 1 || got[0].Band != 4 || got[0].Terms != *entry.Terms || b.started != 0 {
		t.Fatal(got)
	}
	if _, err := p.Lease(t.Context(), Request{Band: 4, Repo: "app", Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	if len(offers(true, true)) != 0 {
		t.Fatal("full pool advertised")
	}
}

func TestCircleQuotaFloor(t *testing.T) {
	p, _ := fixture(t)
	low := 0.0
	p.Agents[0].Quota.Headroom = &low
	c := card.Card{Agents: []card.AgentEntry{{Name: "agent:ada", Skills: []card.Skill{{Sentence: "bashy sprint show"}}, Terms: &card.Terms{Autonomous: "read", Approval: "writes", Response: "branch"}}}}
	if got, err := p.Offers(true, true, c); err != nil || len(got) > 0 {
		t.Fatal(got, err)
	}
}
