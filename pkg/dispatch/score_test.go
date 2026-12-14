package dispatch

import (
	"testing"
	"time"
)

func TestDispatchScore(t *testing.T) {
	now := time.Now()
	soon := now.Add(time.Hour)
	later := now.Add(5 * time.Hour)
	surplus := 35.
	a := Agent{Name: "fresh", Tool: "one", Band: 4, Quota: Reading{Lane: "subscription", Surplus: &surplus, ResetAt: &later}}
	b := a
	b.Name = "expires"
	b.Quota.ResetAt = &soon
	c := Agent{Name: "meter", Tool: "two", Band: 4, Quota: Reading{Lane: "api-key"}}
	items := []Item{{ID: "late", Priority: "p2", Repo: "app"}, {ID: "first", Priority: "p1", Repo: "app", Band: 4, Sprint: 9}, {ID: "high", Band: 5}}
	rules := Limits{VendorMax: map[string]int{"one": 1}, RepoBusy: map[string]int{"app": 1}, AllowPremium: true}
	picks := Match(now, items, []Agent{a, b, c}, rules)
	if len(picks) != 2 || picks[0].Agent.Name != "expires" || picks[0].Item.ID != "first" || picks[1].Agent.Name != "meter" || picks[0].Command != "bashy sprint assign 9 first --agent expires --repo app" || picks[1].Score.Sources["surplus"] != "no history" {
		t.Fatalf("%+v", picks)
	}
	rules.RepoBusy["app"] = 3
	if len(Match(now, items, []Agent{a, b, c}, rules)) != 0 {
		t.Fatal("repo cap or band")
	}
	rules.RepoBusy = nil
	rules.AllowPremium = false
	a.Blocked = "cooldown"
	zero := 0.
	b.Quota.Headroom = &zero
	if len(Match(now, items, []Agent{a, b, c}, rules)) != 0 {
		t.Fatal("cooldown, floor or premium")
	}
	rules.HostBlocked = "pressure"
	if len(Match(now, items, []Agent{{Band: 5}}, rules)) != 0 {
		t.Fatal("pressure")
	}
}
