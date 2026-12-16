package cligw

import (
	"testing"
)

// The mapping from a finished run's usage to the GenAI span must stay on the
// published convention names. A rename here silently returns `cost` to
// "0 matches": the query filters on these exact attribute names.
func TestGenAIObservationUsesPublishedAttributeNames(t *testing.T) {
	u := Usage{InputTokens: 100, OutputTokens: 50, TotalTokens: 150}
	call, result := genAIObservation("codex", "gpt-test", u)
	if call.Operation != "cligw" {
		t.Fatalf("operation = %q, want cligw", call.Operation)
	}
	if call.Provider != "codex" || call.RequestModel != "gpt-test" {
		t.Fatalf("call = %+v, want tool codex model gpt-test", call)
	}
	if result.InputTokens == nil || *result.InputTokens != 100 {
		t.Fatalf("input = %+v, want 100", result.InputTokens)
	}
	if result.OutputTokens == nil || *result.OutputTokens != 50 {
		t.Fatalf("output = %+v, want 50", result.OutputTokens)
	}
	if result.UsageSource != "provider" {
		t.Fatalf("source = %q, want provider (the CLI reported its own counts)", result.UsageSource)
	}
}

func TestGenAIObservationEstimatedUsageMarkedHarness(t *testing.T) {
	u := Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15, Estimated: true}
	_, result := genAIObservation("claude", "unknown-model-xyz", u)
	if result.UsageSource != "harness_estimate" {
		t.Fatalf("source = %q, want harness_estimate", result.UsageSource)
	}
	// An unknown model has no pricing: cost must stay unknown, never zero.
	if result.CostUSD != nil || result.PricingKnown {
		t.Fatalf("result = %+v, want unknown cost, never serialized zero", result)
	}
}

func TestObserveGenAIUsageSkipsEmpty(t *testing.T) {
	// Must not panic and must not record: zero usage means no model call.
	observeGenAIUsage(t.Context(), "codex", "gpt-test", Usage{}, nil)
}
