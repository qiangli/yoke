package team

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
)

func sprintFixture(t *testing.T) {
	t.Helper()
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 791, Holder: "conductor-fixture", Liveness: role.LivenessLive},
			{Number: 790, Holder: "other-conductor", Liveness: role.LivenessLive},
		}, nil
	}
}

func TestApplyWebappScopedToOwnSprint(t *testing.T) {
	fixture(t)
	sprintFixture(t)
	useAgent(t, "conductor-fixture")
	out := run(t, "apply", "webapp", "--scope", "sprint:791")
	for _, want := range []string{"architect:791", "ux-designer:791", "code-reviewer:791"} {
		if !strings.Contains(out, want) {
			t.Fatalf("apply out missing %s: %s", want, out)
		}
	}
	show := run(t, "show", "--scope", "sprint:791", "--json")
	var parsed struct {
		Roles        []Link
		BudgetTotals map[string]int64 `json:"budget_totals"`
	}
	if err := json.Unmarshal([]byte(show), &parsed); err != nil {
		t.Fatal(err)
	}
	// conductor + 3 template roles
	if len(parsed.Roles) != 4 {
		t.Fatalf("roles=%d show=%s", len(parsed.Roles), show)
	}
	if parsed.BudgetTotals["sprint:791"] != 26 {
		t.Fatalf("budget total=%v want 26 (10+8+8)", parsed.BudgetTotals)
	}
	for _, r := range parsed.Roles {
		if strings.HasPrefix(r.Label, "conductor:") {
			continue
		}
		if r.ReportsTo != "conductor:791" {
			t.Fatalf("%s reports to %s", r.Label, r.ReportsTo)
		}
	}
	// Same caller applying to another sprint is refused with a fix line.
	_, err := invoke("apply", "webapp", "--scope", "sprint:790")
	if err == nil || !strings.Contains(err.Error(), "fix:") {
		t.Fatalf("cross-sprint apply should refuse with fix, got %v", err)
	}
}

func TestSaveApplyRoundTripAndTemplatesList(t *testing.T) {
	fixture(t)
	sprintFixture(t)
	useAgent(t, "conductor-fixture")
	run(t, "apply", "webapp", "--scope", "sprint:791")
	run(t, "save", "myteam", "--scope", "sprint:791")
	out := run(t, "templates")
	if !strings.Contains(out, "webapp (shipped)") || !strings.Contains(out, "myteam (saved)") {
		t.Fatalf("templates list: %s", out)
	}
	for _, l := range []string{"architect:791", "ux-designer:791", "code-reviewer:791"} {
		run(t, "rm", l)
	}
	run(t, "apply", "myteam", "--scope", "sprint:791")
	show := run(t, "show", "--scope", "sprint:791")
	if !strings.Contains(show, "architect:791") || !strings.Contains(show, "26 points") && !strings.Contains(show, "budget total: 26") {
		t.Fatalf("round-trip show: %s", show)
	}
}

func TestCallerChainInfoAndBlockingLine(t *testing.T) {
	fixture(t)
	sprintFixture(t)
	info := CallerChainInfo("conductor:791")
	if info.BlockingQuestion != BlockingQuestionLine {
		t.Fatalf("blocking line mismatch")
	}
	if len(info.Links) == 0 || info.Links[0].Label != "conductor:791" {
		t.Fatalf("chain info: %+v", info)
	}
	out := run(t, "chain", "--from", "conductor:791")
	if !strings.Contains(out, BlockingQuestionLine) {
		t.Fatalf("team chain missing blocking line: %s", out)
	}
}

// The shipped release template is one host-scope seat that reports to the
// steward and decides upgrade, install and build (Sprint 865).
func TestApplyReleaseTemplateAtHostScope(t *testing.T) {
	fixture(t)
	out := run(t, "templates")
	if !strings.Contains(out, "release (shipped)") {
		t.Fatalf("templates list: %s", out)
	}
	run(t, "apply", "release", "--scope", "host")
	show := run(t, "show", "--scope", "host", "--json")
	var parsed struct{ Roles []Link }
	if err := json.Unmarshal([]byte(show), &parsed); err != nil {
		t.Fatal(err)
	}
	var seat *Link
	for i := range parsed.Roles {
		if parsed.Roles[i].Label == "release:host" {
			seat = &parsed.Roles[i]
		}
	}
	if seat == nil {
		t.Fatalf("no release:host seat: %s", show)
	}
	if seat.ReportsTo != "steward" || seat.Scope != "host" || seat.Decides == nil ||
		strings.Join(seat.Decides.Kinds, ",") != "upgrade,install,build" {
		t.Fatalf("release seat = %+v decides %+v", seat.Role, seat.Decides)
	}
	// The decides kinds survive save and apply.
	run(t, "save", "myrelease", "--scope", "host")
	run(t, "rm", "release:host")
	run(t, "apply", "myrelease", "--scope", "host")
	if show := run(t, "show", "--scope", "host", "--json"); !strings.Contains(show, `"upgrade"`) {
		t.Fatalf("round-trip lost the decides kinds: %s", show)
	}
}
