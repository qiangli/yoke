package ask

import (
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/team"
)

const ownerWords = "clear up needs you; it is silly if I could not ask you to do it for me"

// The person's own assistant answers a non-risk need on their instruction,
// and the decision records who decided, for whom, and the person's words.
func TestInstructedAgentAnswersUntaggedNeed(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	// An untagged request that waits on a person (a triage report needs no
	// decision and is silent now — todo 8b2f9be8755f), so the on-instruction
	// path has something to answer.
	id := raise(t, "--kind", "action", "--title", "Restart the importer")
	human := showNeed(t, id).Need.Human
	asAgent(t, "assistant-1")
	out, errOut, err := runApprove(t, "allow", id, "--on-instruction", ownerWords, "--reason", "filed p0")
	if err != nil {
		t.Fatalf("allow on instruction: %v (%s)", err, errOut)
	}
	if !strings.Contains(out, "on their instruction") {
		t.Fatalf("output does not say it was on instruction: %q", out)
	}
	d, ok := LoadDecision(id)
	if !ok || d.By != "assistant-1" || d.OnBehalfOf != human || d.Via != ViaInstruction ||
		d.Instruction != ownerWords || d.RuleID != RuleOwnerInstruction || d.Verdict != VerdictAllow {
		t.Fatalf("decision: %+v", d)
	}
	list, _, err := runApprove(t, "list", "--all", "--on-behalf")
	if err != nil || !strings.Contains(list, shortID(id)) {
		t.Fatalf("on-behalf list misses it: %v %q", err, list)
	}
	// The person still overrides the assistant's answer.
	asHuman(t)
	if _, errOut, err := runApprove(t, "deny", id, "--override", "--reason", "no"); err != nil {
		t.Fatalf("human override: %v (%s)", err, errOut)
	}
	if d, _ := LoadDecision(id); d.Verdict != VerdictDeny || d.OnBehalfOf != "" {
		t.Fatalf("override did not win: %+v", d)
	}
}

// Without the person's words the refusal stands and names the fix.
func TestAgentWithoutInstructionRefusedWithFix(t *testing.T) {
	isolateNeeds(t)
	id := raise(t, "--kind", "triage", "--title", "bashy kb: unknown flag")
	asAgent(t, "assistant-1")
	_, _, err := runApprove(t, "allow", id)
	if err == nil || !strings.Contains(err.Error(), "--on-instruction") {
		t.Fatalf("want a refusal naming --on-instruction, got %v", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("a refused answer recorded a decision")
	}
}

// A request with a non-delegable risk tag stays the person's, instruction or not.
func TestInstructionNeverAnswersRiskTaggedNeed(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	id := raise(t, "--kind", "decision", "--title", "Publish to the store?", "--option", "go", "--option", "hold", "--risk", "deploy")
	asAgent(t, "assistant-1")
	_, _, err := runApprove(t, "allow", id, "--option", "go", "--on-instruction", ownerWords)
	if err == nil || !strings.Contains(err.Error(), "deploy") {
		t.Fatalf("want a refusal naming the risk tag, got %v", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("risk-tagged need was decided by an agent")
	}
}

// The assistant sets a delegation only on instruction, capped at 24h and
// never widening a risk tag.
func TestInstructedDelegationCappedNoRisk(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	asAgent(t, "assistant-1")
	if _, err := SetDelegation(Delegation{To: "assistant-1", Kinds: []string{"triage"}}); err == nil || !strings.Contains(err.Error(), "--on-instruction") {
		t.Fatalf("want refusal naming --on-instruction, got %v", err)
	}
	if _, err := SetDelegation(Delegation{To: "assistant-1", AllowRisk: []string{"deploy"}, Instruction: ownerWords}); err == nil {
		t.Fatal("an instructed delegation widened a risk tag")
	}
	d, err := SetDelegation(Delegation{To: "assistant-1", Kinds: []string{"triage"}, Instruction: ownerWords, Expires: time.Now().Add(7 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if d.Expires.After(time.Now().Add(MaxInstructedDelegation+time.Minute)) || d.GrantedBy != "assistant-1" || d.Instruction != ownerWords {
		t.Fatalf("delegation not capped or not attributed: %+v", d)
	}
	none, err := SetDelegation(Delegation{To: "assistant-1", Kinds: []string{"triage"}, Instruction: ownerWords})
	if err != nil || none.Expires.IsZero() {
		t.Fatalf("a no-TTL instructed delegation must still expire: %+v %v", none, err)
	}
}

// A plain deny on instruction clears a risk-tagged need (it grants nothing);
// denying with an option chosen still stays the person's.
func TestInstructionDeniesRiskTaggedNeed(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	id := raise(t, "--kind", "decision", "--title", "Publish to the store?", "--option", "go", "--option", "hold", "--risk", "access")
	asAgent(t, "assistant-1")
	if _, _, err := runApprove(t, "deny", id, "--option", "go", "--on-instruction", ownerWords); err == nil {
		t.Fatal("a deny that picks an option on a risk-tagged need was accepted")
	}
	if _, _, err := runApprove(t, "deny", id, "--on-instruction", ownerWords, "--reason", "outdated"); err != nil {
		t.Fatalf("plain deny on instruction: %v", err)
	}
	d, ok := LoadDecision(id)
	if !ok || d.Allowed() || d.Instruction != ownerWords || d.By != "assistant-1" {
		t.Fatalf("decision = %+v, %v; want an instructed deny by the assistant", d, ok)
	}
}

// seatAssistant seats name in the person's assistant seat: only that seat
// answers on the person's words (story 84c9cc33).
func seatAssistant(t *testing.T, name string) {
	t.Helper()
	writeChainFixture(t, map[string]team.Role{}, name)
}
