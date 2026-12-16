package telemetry

import (
	"testing"

	"go.opentelemetry.io/otel/attribute"
)

// Recorded events carry references, never free text: a prompt, response or
// error string in an attribute would defeat the Tier-1 rule the GenAI spans
// follow.
func TestRecordEventCarriesAttributes(t *testing.T) {
	sr := withRecorder(t)
	RecordEvent(t.Context(), "claim sprint-906",
		attribute.String("cicd.pipeline.run.id", "906"),
		attribute.String("bashy.seat.worker.name", "w1"),
	)
	spans := sr.Ended()
	if len(spans) != 1 {
		t.Fatalf("ended spans = %d, want 1", len(spans))
	}
	if spans[0].Name() != "claim sprint-906" {
		t.Fatalf("span name = %q", spans[0].Name())
	}
	got := spanAttributes(spans[0].Attributes())
	if got["cicd.pipeline.run.id"] != "906" || got["bashy.seat.worker.name"] != "w1" {
		t.Fatalf("attributes = %v", got)
	}
}

func TestStringAttrSkipsBlanks(t *testing.T) {
	if _, ok := StringAttr("bashy.seat.worker.model", ""); ok {
		t.Fatal("blank value produced an attribute")
	}
	if a, ok := StringAttr("bashy.seat.worker.model", "m"); !ok || a.Value.AsString() != "m" {
		t.Fatal("non-blank value produced no attribute")
	}
}
