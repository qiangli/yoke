package otelquery

import (
	"bytes"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestStagesCommandRecordsSafeBatch(t *testing.T) {
	sr := tracetest.NewSpanRecorder()
	old := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(sr)))
	t.Cleanup(func() { otel.SetTracerProvider(old) })
	cmd := NewCommand()
	cmd.SetArgs([]string{"stages"})
	cmd.SetIn(strings.NewReader(`[{"command":"apps","verb":"discover","stage":"query","door":"search","duration_ms":900,"exit_status":0,"counts":{"requests":1,"candidates":3}}]`))
	cmd.SetOut(&bytes.Buffer{})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	spans := sr.Ended()
	if len(spans) != 1 || spans[0].Name() != "stage query" {
		t.Fatalf("stages: %+v", spans)
	}
	for _, attr := range spans[0].Attributes() {
		if string(attr.Key) == "candidates.count" && attr.Value.AsInt64() == 3 {
			return
		}
	}
	t.Fatal("candidate count missing")
}
