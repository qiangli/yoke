package cligw

import (
	"context"

	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/telemetry"
)

// cligwCoverageScope marks spans observed from the gateway's worker and
// session paths: the vendor CLI ran in a subprocess and reported its own
// usage, so this is a harness observation, never first-party provider data.
// See chat/genai.go for the same distinction on the chat path.
const cligwCoverageScope = "cligw_worker"

// genAIObservation maps one finished worker/session turn to the GenAI call
// and result the telemetry span carries. It is pure so the mapping is
// unit-testable without a span recorder: attribute names must stay on the
// published convention, and a test pins them.
func genAIObservation(tool, model string, u Usage) (telemetry.GenAICall, telemetry.GenAICallResult) {
	call := telemetry.GenAICall{
		Operation:        "cligw",
		Provider:         tool,
		RequestModel:     model,
		CoverageScope:    cligwCoverageScope,
		CoverageComplete: false,
	}
	result := telemetry.GenAICallResult{
		InputTokens:  &u.InputTokens,
		OutputTokens: &u.OutputTokens,
	}
	if u.Estimated {
		result.UsageSource = "harness_estimate"
	} else {
		result.UsageSource = "provider"
	}
	if cost, known := llmbudget.EstimatedCostUSD(model, u.InputTokens+u.OutputTokens); known {
		result.CostUSD = &cost
		result.PricingKnown = true
	}
	return call, result
}

// observeGenAIUsage records one finished turn's token use as a GenAI span,
// so `bashy otel cost` and the sprint tokens line read it from the OTel
// trace store. The worker parses usage from every run; without this call
// that usage never reaches telemetry and cost reports "0 matches" after a
// day of agent runs. Telemetry is optional: with no exporter configured the
// span lands in the bounded local spool, and recording never fails the run.
func observeGenAIUsage(ctx context.Context, tool, model string, u Usage, runErr error) {
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.TotalTokens == 0 {
		return
	}
	call, result := genAIObservation(tool, model, u)
	call.Venue = telemetry.GenAIVenue(ctx)
	_, endCall := telemetry.StartGenAICall(ctx, call)
	endCall(result, runErr)
}
