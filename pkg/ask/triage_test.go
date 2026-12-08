package ask

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/team"
)

func triageFixture(t *testing.T, admin team.Role) {
	t.Helper()
	writeChainFixture(t, map[string]team.Role{
		"intake": {Label: "intake", ReportsTo: "admin:autofix", Holder: "intake-agent", Scope: "host",
			Decides: &team.Decisions{Kinds: []string{"info", "decision"}}},
		"admin:autofix": admin,
	}, "")
}

func adminRole(holder string, kinds ...string) team.Role {
	return team.Role{Label: "admin:autofix", ReportsTo: "steward", Holder: holder, Scope: "host",
		Decides: &team.Decisions{Kinds: kinds}}
}

func TestTriageLandsOnAutofix(t *testing.T) {
	isolateNeeds(t)
	triageFixture(t, adminRole("autofix-agent", "triage"))
	asAgent(t, "intake-agent")
	id, err := RaiseTriage(context.Background(), "123", "Saturday hours", "feature", "")
	if err != nil {
		t.Fatal(err)
	}
	n := mustFind(t, id).Approval.Need
	if n.Kind != NeedTriage || n.Urgency != "low" || !slices.Equal(n.Refs, []string{"todo:123"}) ||
		n.CurrentLink != "admin:autofix" || n.Holder != "autofix-agent" {
		t.Fatalf("triage need: %+v route %+v", n, n.RequestRoute)
	}
	// The CLI spelling routes the same way.
	cliID := raise(t, "--kind", "triage", "--title", "Weekend hours")
	if n := mustFind(t, cliID).Approval.Need; n.CurrentLink != "admin:autofix" {
		t.Fatalf("cli triage landed on %s", n.CurrentLink)
	}
	// The seated triage holder may answer it.
	asAgent(t, "autofix-agent")
	if _, _, err := runApprove(t, "allow", id); err != nil {
		t.Fatalf("autofix holder answering triage: %v", err)
	}
}

func TestTriageClimbsToStewardWhenAutofixCannotTakeIt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		admin team.Role
	}{
		{"vacant", adminRole("", "triage")},
		{"lapsed", func() team.Role {
			r := adminRole("autofix-agent", "triage")
			r.Expires = time.Now().Add(-time.Hour)
			return r
		}()},
		{"without triage in decides", adminRole("autofix-agent", "info", "decision")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateNeeds(t)
			if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
				t.Fatal(err)
			}
			triageFixture(t, tc.admin)
			asAgent(t, "intake-agent")
			id, err := RaiseTriage(context.Background(), "todo:77", "Checkout is broken", "bug", "")
			if err != nil {
				t.Fatal(err)
			}
			n := mustFind(t, id).Approval.Need
			if n.Kind != NeedTriage || n.Urgency != "normal" ||
				n.CurrentLink != "steward" || n.Holder != "steward-agent" {
				t.Fatalf("triage need: %+v route %+v", n, n.RequestRoute)
			}
			if tc.name == "without triage in decides" {
				asAgent(t, "autofix-agent")
				if _, _, err := runApprove(t, "allow", id); err == nil {
					t.Fatal("a role without triage in decides answered a triage request")
				}
			}
		})
	}
}

func TestRaiseTriageRuntimeIsUrgentInfoNotice(t *testing.T) {
	isolateNeeds(t)
	triageFixture(t, adminRole("autofix-agent", "triage"))
	asAgent(t, "intake-agent")
	for _, tier := range []string{"p0", "runtime"} {
		id, err := RaiseTriage(context.Background(), "88", "Client crashed on launch", tier, "low")
		if err != nil {
			t.Fatal(err)
		}
		n := mustFind(t, id).Approval.Need
		if n.Kind != NeedInfo || n.Urgency != "urgent" || !slices.Equal(n.Refs, []string{"todo:88"}) {
			t.Fatalf("runtime %s need: %+v", tier, n)
		}
		// A decided notice does not shadow the next tier spelling's check.
		if _, err := Decide(id, Decision{Verdict: VerdictAllow}, DecideOpts{Caller: Caller{Human: "olivia"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := RaiseTriage(context.Background(), "", "No todo", "bug", ""); err == nil {
		t.Fatal("triage without a todo id must fail")
	}
	if _, err := RaiseTriage(context.Background(), "1", "Bad urgency", "bug", "now"); err == nil {
		t.Fatal("triage with an unknown urgency must fail")
	}
}

func TestRaiseTriageAppCarriesAppAndLabels(t *testing.T) {
	isolateNeeds(t)
	triageFixture(t, adminRole("autofix-agent", "triage"))
	asAgent(t, "intake-agent")
	id, err := RaiseTriageApp(context.Background(), "shop", "todo:9", "Open on a new day", "feature", "", []string{"hours"})
	if err != nil {
		t.Fatal(err)
	}
	if n := mustFind(t, id).Approval.Need; n.App != "shop" || !slices.Equal(n.Labels, []string{"hours"}) {
		t.Fatalf("need = app %q labels %v", n.App, n.Labels)
	}
}
