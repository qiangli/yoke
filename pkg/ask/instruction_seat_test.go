package ask

import (
	"strings"
	"testing"
)

// Story 84c9cc33 (the S4 caller): only the agent holding the person's
// assistant seat records a decision on the person's words, and never on a
// request it raised itself. hitl contract A-55 to A-57.

// A-55: an agent that does not hold the assistant seat is refused, even
// with the person's words, and the refusal names who answers instead.
func TestInstructionRefusedWithoutAssistantSeat(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	id := raise(t, "--kind", "triage", "--title", "bashy git: unknown flag")
	asAgent(t, "worker-9")
	_, _, err := runApprove(t, "allow", id, "--on-instruction", ownerWords)
	if err == nil || !strings.Contains(err.Error(), "does not hold") || !strings.Contains(err.Error(), "assistant seat") || !strings.Contains(err.Error(), "bashy team show") {
		t.Fatalf("want a refusal naming the assistant seat and bashy team show, got %v", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("an agent outside the seat recorded a decision on the person's words")
	}
}

// A-56: the seated assistant does not answer a request it raised itself.
func TestInstructionRefusedOnAssistantsOwnRequest(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "assistant-1")
	asAgent(t, "assistant-1")
	id := raise(t, "--kind", "triage", "--title", "a request the assistant filed")
	_, _, err := runApprove(t, "allow", id, "--on-instruction", ownerWords)
	if err == nil || !strings.Contains(err.Error(), "never decides its own request") {
		t.Fatalf("want the own-request refusal, got %v", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("the assistant decided its own request")
	}
}

// A-57: with the assistant seat empty, no agent answers on the person's words.
func TestInstructionRefusedWhenAssistantSeatEmpty(t *testing.T) {
	isolateNeeds(t)
	seatAssistant(t, "")
	id := raise(t, "--kind", "triage", "--title", "nobody holds the seat")
	asAgent(t, "assistant-1")
	_, _, err := runApprove(t, "allow", id, "--on-instruction", ownerWords)
	if err == nil || !strings.Contains(err.Error(), "assistant seat") {
		t.Fatalf("want a refusal naming the empty seat, got %v", err)
	}
	if _, ok := LoadDecision(id); ok {
		t.Fatal("a decision was recorded with the assistant seat empty")
	}
}

// The refusal for an agent that may not answer no longer tells every agent
// to rerun with --on-instruction; it names the assistant seat.
func TestNotYoursRefusalNamesTheAssistantSeat(t *testing.T) {
	err := needDeciderRefusal("intruder", "tester")
	if err == nil || !strings.Contains(err.Error(), "the agent holding tester's assistant seat answers it with --on-instruction") || strings.Contains(err.Error(), "rerun with") {
		t.Fatalf("refusal = %v", err)
	}
}
