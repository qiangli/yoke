package telemetry

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// RecordEvent records one instantaneous Tier-1 occurrence as a span and ends
// it. It is for facts the store must hold, not for sampled observations:
// sprint and steward lifecycle events, quota and admission decisions. The
// span carries references (ids, names, counts), never free text: prompts,
// responses, error strings and message bodies stay out of attributes by the
// same rule that keeps them out of GenAI spans.
//
// Callers use the published OpenTelemetry convention names where one exists
// (cicd.*, gen_ai.*) and bashy.* names otherwise; see the caller for which
// convention each attribute follows. Telemetry stays optional: with no
// exporter configured the span lands in the bounded local spool, and
// recording never fails the caller.
func RecordEvent(ctx context.Context, spanName string, attrs ...attribute.KeyValue) {
	if ctx == nil {
		ctx = context.Background()
	}
	_, span := otel.Tracer(instrumentationName).Start(ctx, spanName,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(attrs...),
	)
	span.End()
}

// StringAttr builds one Tier-1 string attribute, skipping blanks so absent
// seats and unknown models leave no empty-string attributes behind.
func StringAttr(key, value string) (attribute.KeyValue, bool) {
	if value == "" {
		return attribute.KeyValue{}, false
	}
	return attribute.String(key, value), true
}
