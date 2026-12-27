package ask

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/principal"
)

// A delegation names one agent. "unattributed" is the front door's name for a
// session nobody can name: it stands for every such session, not for one agent.

// asUnnamed is a session the front door could not name, as its refusal records it.
func asUnnamed(t *testing.T) {
	t.Helper()
	principal.RecordHarness("unattributed")
	t.Cleanup(func() { principal.RecordHarness("") })
}

func TestDelegateNamesOneAgent(t *testing.T) {
	isolateNeeds(t)
	for _, to := range []string{"unattributed", " Unattributed "} {
		if _, err := SetDelegation(Delegation{To: to}); err == nil || !strings.Contains(err.Error(), "a delegation must name one agent") {
			t.Fatalf("delegate --to %q: err = %v, want the refusal", to, err)
		}
	}
	if d, ok := ActiveDelegation(time.Now()); ok {
		t.Fatalf("a refused delegation was written: %+v", d)
	}
	if _, err := SetDelegation(Delegation{To: "steward-agent"}); err != nil {
		t.Fatalf("an agent's name was refused: %v", err)
	}
}

// A record set to that name before this rule covers nobody: at raise time, for
// a needs request and for an approval with an argv.
func TestDelegationToTheUnnamedCoversNobody(t *testing.T) {
	isolateNeeds(t)
	if err := writeDelegation(Delegation{SchemaVersion: ApproveSchemaVersion, Human: principalName(), To: "unattributed", Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if d, ok := ActiveDelegation(time.Now()); ok {
		t.Fatalf("a delegation to %q is active", d.To)
	}
	id := raise(t, "--kind", "approval", "--title", "Merge?", "--key", "unnamed")
	if r := mustFind(t, id); r.Approval.Need.Route != RouteHuman || NeedState(r, time.Now()) != "open" {
		t.Fatalf("a request was delegated to the unnamed: route %q, state %s", r.Approval.Need.Route, NeedState(r, time.Now()))
	}
	legacy := raise(t, "--", "rm", "-rf", "build")
	asUnnamed(t)
	if _, _, err := runApprove(t, "allow", "key:unnamed"); !errors.Is(err, ErrNotYours) {
		t.Fatalf("the unnamed answered a needs request: %v", err)
	}
	if _, _, err := runApprove(t, "allow", legacy); err == nil {
		t.Fatal("the unnamed allowed an approval with an argv")
	}
	if v := showNeed(t, legacy); v.Decision != nil {
		t.Fatalf("a refused allow was recorded: %+v", v.Decision)
	}
}

// The refusal to a session nobody can name names a fix that works and never
// sends the person to delegate to it; a named agent is still told the
// delegation that would let it answer.
func TestUnnamedAgentRefusalNamesAWorkingFix(t *testing.T) {
	isolateNeeds(t)
	legacy := raise(t, "--", "rm", "-rf", "build")
	asUnnamed(t)
	_, _, err := runApprove(t, "allow", legacy)
	if err == nil {
		t.Fatal("the unnamed allowed an approval with an argv")
	}
	if strings.Contains(err.Error(), "delegate --to unattributed") {
		t.Fatalf("the refusal sends the person to the unnamed: %v", err)
	}
	if !strings.Contains(err.Error(), bus.AgentIDGuidance()) {
		t.Fatalf("the refusal names no way for the session to take a name: %v", err)
	}
	principal.RecordHarness("")
	asAgent(t, "any-agent")
	if _, _, err := runApprove(t, "allow", legacy); err == nil || !strings.Contains(err.Error(), "bashy approve delegate --to any-agent") {
		t.Fatalf("a named agent is no longer told its delegation: %v", err)
	}
}
