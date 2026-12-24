package ask

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/team"
)

func writeChainFixture(t *testing.T, roles map[string]team.Role, assistant string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"roles": roles, "assistant": assistant})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("BASHY_HOME"), "team")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func setSprintSeats(t *testing.T, seats ...role.SprintSeat) {
	t.Helper()
	old := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) { return seats, nil }
	t.Cleanup(func() { role.SprintSeats = old })
}

func assertLanding(t *testing.T, v approvalView, link, holder string, hops ...string) {
	t.Helper()
	n := v.Need
	wantRoute, wantDelegate := RouteDelegate, holder // the pre-chain fields keep their meaning
	if link == "owner" {
		wantRoute, wantDelegate = RouteHuman, ""
	}
	if n == nil || n.Route != wantRoute || n.Delegate != wantDelegate || n.RequestRoute == nil || n.CurrentLink != link ||
		n.Holder != holder || v.Holder != holder || v.HeldAt != link || n.NextClimb.IsZero() != (link == "owner") {
		t.Fatalf("view %+v, need %+v, want %s at %s", v, n, holder, link)
	}
	var got []string
	for _, hop := range n.Hops {
		if hop.At.IsZero() {
			t.Fatalf("hop missing time: %+v", hop)
		}
		got = append(got, hop.Link+" "+hop.Why)
	}
	if !slices.Equal(got, hops) {
		t.Fatalf("hops = %v, want %v", got, hops)
	}
	if !v.Continue || v.Wait != "bashy approve wait "+v.ID {
		t.Fatalf("reply lacks the next command: %+v", v)
	}
}

func TestChainCustomRoleStartsAtParent(t *testing.T) {
	isolateNeeds(t)
	policy := &team.Decisions{Kinds: []string{"info", "decision"}}
	writeChainFixture(t, map[string]team.Role{
		"regional": {Label: "regional", ReportsTo: "steward", Holder: "regional-agent", Scope: "host", Decides: policy},
		"site":     {Label: "site", ReportsTo: "regional", Holder: "site-agent", Scope: "host", Decides: policy},
	}, "assistant-agent")
	var target, subject string
	old := notifyFn
	notifyFn = func(_, to, body string) error { target, subject = to, body; return nil }
	t.Cleanup(func() { notifyFn = old })
	asAgent(t, "site-agent")
	id, reply, err := runApprove(t, "request", "--kind", "info", "--title", "Check the site")
	if err != nil {
		t.Fatal(err)
	}
	id = strings.TrimSpace(id)
	if !strings.Contains(reply, "regional-agent (regional) has the request") ||
		!strings.Contains(reply, "Continue other work or run bashy approve wait "+id) {
		t.Fatalf("text reply: %q", reply)
	}
	if target != "regional-agent" || !strings.Contains(subject, id) {
		t.Fatalf("routing notification: %s %s", target, subject)
	}
	v := showNeed(t, id)
	assertLanding(t, v, "regional", "regional-agent", "regional landed")
	if v.NeedContext == nil || !slices.Contains(v.Chain, "regional (regional-agent)") || len(v.History) == 0 || !strings.Contains(v.Description, "Check the site") {
		t.Fatalf("approve show context: %+v", v.NeedContext)
	}
	if !slices.Equal(v.Need.Chain, []string{"site", "regional", "steward", "assistant", "owner"}) {
		t.Fatalf("chain: %v", v.Need.Chain)
	}
	// The refusal keeps the wording the hitl contract pins; the holder is in
	// `approve show` (v.Holder above).
	if _, _, err := runApprove(t, "allow", id); !errors.Is(err, ErrNotYours) ||
		!strings.Contains(err.Error(), "(site-agent is not olivia's delegate for this request)") {
		t.Fatalf("agent below the request should be refused: %v", err)
	}
	second := raise(t, "--kind", "info", "--title", "Check another site")
	asAgent(t, "regional-agent")
	if _, _, err := runApprove(t, "allow", id); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "assistant-agent")
	if _, _, err := runApprove(t, "allow", second); err != nil {
		t.Fatalf("agent above the current link: %v", err)
	}
}

func TestChainUnseatedCallerAndConductorLiveness(t *testing.T) {
	isolateNeeds(t)
	if _, err := SetDelegation(Delegation{To: "director-agent"}); err != nil {
		t.Fatal(err)
	}
	setSprintSeats(t,
		role.SprintSeat{Number: 1, Holder: "old-conductor", Liveness: role.LivenessLapsed},
		role.SprintSeat{Number: 2, Holder: "live-conductor", Liveness: role.LivenessLive},
		role.SprintSeat{Number: 3, Liveness: role.LivenessVacant},
	)
	asAgent(t, "vendor-harness")
	id := raise(t, "--kind", "decision", "--title", "No role, sprint or story")
	assertLanding(t, showNeed(t, id), "steward", "director-agent", "steward landed")
	t.Setenv("WEAVE_STORY", "1/fixture")
	id = raise(t, "--kind", "decision", "--title", "Lapsed conductor")
	assertLanding(t, showNeed(t, id), "steward", "director-agent", "conductor:1 skipped-lapsed", "steward landed")
	id = raise(t, "--kind", "decision", "--title", "Explicit sprint overrides the run", "--sprint", "2")
	assertLanding(t, showNeed(t, id), "conductor:2", "live-conductor", "conductor:2 landed")
	id = raise(t, "--kind", "decision", "--title", "Vacant conductor", "--sprint", "3")
	assertLanding(t, showNeed(t, id), "steward", "director-agent", "conductor:3 skipped-vacant", "steward landed")
}

func TestChainReservedTagRequiresPersonAllowance(t *testing.T) {
	isolateNeeds(t)
	writeChainFixture(t, nil, "assistant-agent")
	asAgent(t, "vendor-harness")
	person := raise(t, "--kind", "approval", "--title", "Deploy without allowance", "--risk", "deploy")
	assertLanding(t, showNeed(t, person), "owner", "olivia", "assistant tag-to-final", "assistant skipped-scope", "owner landed")
	if !NeedsHuman(mustFind(t, person), time.Now()) {
		t.Fatal("the person's notify route must see the request")
	}

	// An allowance in a delegation naming another agent does not reach the
	// assistant seat (Sprint 791 K9 F4A): the request still goes to the person.
	asHuman(t)
	if _, err := SetDelegation(Delegation{To: "director-agent", AllowRisk: []string{"deploy"}}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "vendor-harness")
	other := raise(t, "--kind", "approval", "--title", "Deploy, allowance for another agent", "--risk", "deploy")
	assertLanding(t, showNeed(t, other), "owner", "olivia", "assistant tag-to-final", "assistant skipped-scope", "owner landed")

	asHuman(t)
	if _, err := SetDelegation(Delegation{To: "assistant-agent", AllowRisk: []string{"deploy"}}); err != nil {
		t.Fatal(err)
	}
	asAgent(t, "vendor-harness")
	out, _, err := runApprove(t, "request", "--json", "--kind", "approval", "--title", "Deploy with allowance", "--risk", "deploy")
	var v approvalView
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	assertLanding(t, v, "assistant", "assistant-agent", "assistant tag-to-final", "assistant landed")
	if NeedsHuman(mustFind(t, v.ID), time.Now()) {
		t.Fatal("a request assigned to the assistant must not alert the person")
	}
	asAgent(t, "director-agent")
	if _, _, err := runApprove(t, "allow", v.ID); !errors.Is(err, ErrNotYours) {
		t.Fatalf("steward cannot answer a person-only tag: %v", err)
	}
	asAgent(t, "assistant-agent")
	if _, _, err := runApprove(t, "allow", person); !errors.Is(err, ErrNotYours) {
		t.Fatalf("assistant cannot take a request already routed to the person: %v", err)
	}
	if _, _, err := runApprove(t, "allow", v.ID); err != nil {
		t.Fatal(err)
	}
	d, ok := LoadDecision(v.ID)
	if !ok || d.By != "assistant-agent" || d.Via != ViaAgent || d.OnBehalfOf != "olivia" {
		t.Fatalf("assistant decision: %+v", d)
	}
	if _, _, err := runApprove(t, "wait", v.ID, "--timeout", "1s"); err != nil {
		t.Fatalf("recorded decision should satisfy wait: %v", err)
	}
}

func TestChainCallerWithSeveralConductors(t *testing.T) {
	isolateNeeds(t)
	if _, err := SetDelegation(Delegation{To: "director-agent", Sprints: []string{"1", "2"}}); err != nil {
		t.Fatal(err)
	}
	const first = "1b48ac73-a409-4eea-8251-b250bb6472ad"
	const second = "4e4a78e0-c412-4bbb-b9fb-aeb63f6fd3f7"
	setSprintSeats(t,
		role.SprintSeat{Number: 1, Holder: "same-agent", HolderInstance: first, Liveness: role.LivenessLive},
		role.SprintSeat{Number: 2, Holder: "same-agent", HolderInstance: second, Liveness: role.LivenessLive},
	)
	asAgent(t, "same-agent")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/same-agent@olivia")
	if _, _, err := runApprove(t, "request", "--kind", "info", "--title", "Ambiguous"); err == nil ||
		!strings.Contains(err.Error(), "conductor:1, conductor:2") ||
		!strings.Contains(err.Error(), "bashy approve request --from conductor:1") {
		t.Fatalf("ambiguous conductor: %v", err)
	}
	if pending, err := PendingNeeds(); err != nil || len(pending) != 0 {
		t.Fatalf("ambiguous request was queued: %v, %v", pending, err)
	}
	// --from must name a role this process holds (Sprint 791 K9 F3A): without
	// conductor:2's instance it is refused; with it, the request starts there.
	if _, _, err := runApprove(t, "request", "--kind", "info", "--title", "Unheld role", "--from", "conductor:2"); err == nil ||
		!strings.Contains(err.Error(), "does not hold conductor:2") {
		t.Fatalf("--from an unheld role was accepted: %v", err)
	}
	t.Setenv("BASHY_INSTANCE", second)
	id := raise(t, "--kind", "info", "--title", "Explicit role", "--from", "conductor:2")
	t.Setenv("BASHY_INSTANCE", "")
	v := showNeed(t, id)
	assertLanding(t, v, "steward", "director-agent", "steward landed")
	if v.Need.Chain[0] != "conductor:2" || v.Sprint != "2" {
		t.Fatalf("explicit role chain: %v, sprint %q", v.Need.Chain, v.Sprint)
	}
	t.Setenv("BASHY_INSTANCE", first)
	id = raise(t, "--kind", "info", "--title", "Resolved by calling instance")
	v = showNeed(t, id)
	assertLanding(t, v, "steward", "director-agent", "steward landed")
	if v.Need.Chain[0] != "conductor:1" || v.Sprint != "1" {
		t.Fatalf("instance chain: %v, sprint %q", v.Need.Chain, v.Sprint)
	}
}

func TestStoredDelegateRouteStillAnswers(t *testing.T) {
	isolateNeeds(t)
	if _, err := SetDelegation(Delegation{To: "director-agent", AllowRisk: []string{"deploy"}}); err != nil {
		t.Fatal(err)
	}
	r, err := Raise(ApprovalSpec{Source: SourceNeeds, need: &Need{
		Kind: "approval", Human: "olivia", Route: RouteDelegate, Delegate: "director-agent", Risk: []string{"deploy"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	asAgent(t, "director-agent")
	if _, _, err := runApprove(t, "allow", r.ID); err != nil {
		t.Fatal(err)
	}
	d, ok := LoadDecision(r.ID)
	if !ok || d.Via != ViaDelegate || d.OnBehalfOf != "olivia" {
		t.Fatalf("legacy delegate decision: %+v", d)
	}
}
