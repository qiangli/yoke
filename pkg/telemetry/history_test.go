//go:build !aix

package telemetry

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestHistoryProjectionAndEstimate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, ms := range []int64{10, 20, 30, 40, 100} {
		line, _ := json.Marshal(map[string]any{"_time": "2026-12-03T00:00:00Z", "cmd_name": "apps", "cmd_verb": "discover", "stage_name": "query", "door_id": "search", "duration_ms": ms, "cmd_exit_code": 0})
		f.Write(append(line, '\n'))
	}
	legacy, _ := json.Marshal(map[string]any{"_time": "2026-12-03T00:00:00Z", "cmd_name": "/private/person/tool", "duration_ms": 5, "cmd_exit_code": "0"})
	f.Write(append(legacy, '\n'))
	f.Close()
	rows, err := ReadHistoryFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := SummarizeHistory(rows)
	if len(got) != 2 || got[0].Runs != 5 || got[0].Duration.MedianMS != 30 || got[0].Duration.P90MS != 100 || got[1].Command != "tool" {
		t.Fatalf("history: %+v", got)
	}
	if _, ok := Estimate(nil); ok {
		t.Fatal("first run must have no history")
	}
}

func TestStageOutlierIsMarkedInExportProjection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	var lines []byte
	for i := 0; i < 6; i++ {
		ms := 10
		if i == 5 {
			ms = 100
		}
		line, _ := json.Marshal(map[string]any{"_time": "2026-12-03T00:00:00Z", "cmd_name": "apps", "cmd_verb": "discover", "stage_name": "query", "door_id": "search", "duration_ms": ms, "cmd_exit_code": 0})
		lines = append(lines, append(line, '\n')...)
	}
	if err := os.WriteFile(path, lines, 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadHistoryFile(path)
	if err != nil || len(rows) != 6 || !rows[5].Anomaly {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	if got := SummarizeHistory(rows); len(got) != 1 || got[0].Anomalies != 1 {
		t.Fatalf("stats=%+v", got)
	}
}

func TestInvocationSpanRejectsPrivateValues(t *testing.T) {
	secret := "fixture-private-secret-123456789"
	person := "private-person-value-12345"
	t.Setenv("PROFILE_PRIVATE", person)
	t.Setenv("TOKEN_PRIVATE", secret)
	profile := filepath.Join(t.TempDir(), "profile.yaml")
	if err := os.WriteFile(profile, []byte("name: "+person), 0600); err != nil {
		t.Fatal(err)
	}
	sr := withRecorder(t)
	h := ExecMiddleware(func(context.Context, []string) error { return nil })
	_ = h(context.Background(), []string{"/bin/bashy", "apps", "discover", "--profile", profile, "--token", secret, person})
	_, end := BeginInvocation(context.Background(), "apps", "discover")
	end(0)
	if err := RecordStage(context.Background(), "apps", "discover", "query", "search", time.Millisecond, 0, false, StageCounts{Requests: 1}); err != nil {
		t.Fatal(err)
	}
	var historySpans []sdktrace.ReadOnlySpan
	for _, span := range sr.Ended() {
		if !strings.HasPrefix(span.Name(), "command ") && !strings.HasPrefix(span.Name(), "stage ") {
			continue
		}
		historySpans = append(historySpans, span)
		for _, attr := range span.Attributes() {
			value := attr.Value.Emit()
			for _, private := range []string{secret, person, profile} {
				if strings.Contains(value, private) {
					t.Fatalf("private value in %s", attr.Key)
				}
			}
		}
	}
	spool := filepath.Join(t.TempDir(), "export.jsonl")
	exporter, err := newSpoolExporter(spool)
	if err != nil {
		t.Fatal(err)
	}
	if err := exporter.ExportSpans(context.Background(), historySpans); err != nil {
		t.Fatal(err)
	}
	if err := exporter.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(spool)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{secret, person, profile} {
		if strings.Contains(string(contents), private) {
			t.Fatalf("private value in exported span")
		}
	}
}

func TestInvocationFakeClockAndOutlier(t *testing.T) {
	sr := withRecorder(t)
	clock := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	now := func() time.Time { return clock }
	for _, duration := range []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond} {
		end := startInvocationAt(context.Background(), "apps", "discover", now)
		clock = clock.Add(duration)
		end(0)
	}
	spans := sr.Ended()
	if len(spans) != 6 {
		t.Fatalf("spans=%d", len(spans))
	}
	last := spans[5]
	if last.EndTime().Sub(last.StartTime()) != 100*time.Millisecond {
		t.Fatalf("duration=%s", last.EndTime().Sub(last.StartTime()))
	}
	for _, attr := range last.Attributes() {
		if string(attr.Key) == "run.anomaly" && attr.Value.AsBool() {
			return
		}
	}
	t.Fatal("outlier has no anomaly flag")
}

func TestSlowDoorStageSpanAndStats(t *testing.T) {
	sr := withRecorder(t)
	end := time.Date(2026, 12, 3, 0, 0, 1, 0, time.UTC)
	if err := RecordStageAt(context.Background(), "apps", "discover", "query", "search", 900*time.Millisecond, 0, false, StageCounts{Requests: 1, Candidates: 3}, end); err != nil {
		t.Fatal(err)
	}
	spans := sr.Ended()
	if len(spans) != 1 || spans[0].EndTime().Sub(spans[0].StartTime()) != 900*time.Millisecond {
		t.Fatalf("stage span: %+v", spans)
	}
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	exporter, err := newSpoolExporter(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = exporter.ExportSpans(context.Background(), spans); err != nil {
		t.Fatal(err)
	}
	if err = exporter.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadHistoryFile(path)
	if err != nil {
		t.Fatal(err)
	}
	summary := SummarizeHistory(rows)
	if len(summary) != 1 || summary[0].Stage != "query" || summary[0].Door != "search" || summary[0].Duration.P90MS != 900 || summary[0].Requests != 1 || summary[0].Candidates != 3 {
		t.Fatalf("slow door stats: %+v", summary)
	}
}

// A 10 ms command is the stated typical baseline: recording may add at most
// 100 microseconds (1%). The fastest command must remain below 1 ms added.
func TestRecordingOverheadBudget(t *testing.T) {
	old := otel.GetTracerProvider()
	defer otel.SetTracerProvider(old)
	run := func(provider sdktrace.SpanProcessor, on bool) time.Duration {
		if on {
			otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(provider)))
		} else {
			otel.SetTracerProvider(noop.NewTracerProvider())
		}
		h := ExecMiddleware(func(context.Context, []string) error { return nil })
		const iterations = 2000
		start := time.Now()
		for i := 0; i < iterations; i++ {
			_ = h(context.Background(), []string{"true"})
		}
		return time.Since(start) / iterations
	}
	// A batch processor models the production asynchronous exporter.
	processor := sdktrace.NewBatchSpanProcessor(tracetest.NewInMemoryExporter())
	defer processor.Shutdown(context.Background())
	off := run(processor, false)
	on := run(processor, true)
	added := on - off
	t.Logf("off=%s on=%s added=%s per trivial command", off, on, added)
	if added > 100*time.Microsecond {
		t.Fatalf("recording added %s per trivial command (budget 100us: 1%% of 10ms; fastest ceiling 1ms)", added)
	}
}
