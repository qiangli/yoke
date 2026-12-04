//go:build !aix

package telemetry

import (
	"context"
	"errors"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// StageCounts contains only numeric facts from a stage. No input text is accepted.
type StageCounts struct {
	Requests         int `json:"requests"`
	Candidates       int `json:"candidates"`
	CacheHits        int `json:"cache_hits"`
	BuildsStarted    int `json:"builds_started"`
	BuildsPassed     int `json:"builds_passed"`
	BuildsRegistered int `json:"builds_registered"`
}

// StageContext extracts the adapter's parent trace without reading arguments.
func StageContext(ctx context.Context) context.Context {
	if parent := os.Getenv("BASHY_STAGE_TRACEPARENT"); parent != "" {
		return otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier{"traceparent": parent})
	}
	return ctx
}

// RecordStage creates one child span using a single call after the stage ends.
// The name and door are constrained to the public stage vocabulary.
func RecordStage(ctx context.Context, command, verb, stage, door string, duration time.Duration, status int, timeout bool, counts StageCounts) error {
	return RecordStageAt(ctx, command, verb, stage, door, duration, status, timeout, counts, time.Now())
}

func RecordStageAt(ctx context.Context, command, verb, stage, door string, duration time.Duration, status int, timeout bool, counts StageCounts, end time.Time) error {
	if !allowedStage(stage) || !allowedDoor(door) || !allowedVerb(verb) || duration < 0 || duration > 24*time.Hour || !validStageCounts(counts) {
		return errors.New("invalid stage report")
	}
	command = safeCommand(command)
	attrs := []attribute.KeyValue{
		attribute.String("cmd.name", command), attribute.String("cmd.verb", verb), attribute.String("stage.name", stage),
		attribute.Int("cmd.exit_code", status), attribute.Int64("cmd.duration_ms", duration.Milliseconds()),
		attribute.Bool("cmd.timeout", timeout),
		attribute.Int("requests.count", counts.Requests), attribute.Int("candidates.count", counts.Candidates),
		attribute.Int("cache_hits.count", counts.CacheHits), attribute.Int("builds_started.count", counts.BuildsStarted),
		attribute.Int("builds_passed.count", counts.BuildsPassed), attribute.Int("builds_registered.count", counts.BuildsRegistered),
	}
	if door != "" {
		attrs = append(attrs, attribute.String("door.id", door))
	}
	_, span := otel.Tracer(instrumentationName).Start(ctx, "stage "+stage, trace.WithTimestamp(end.Add(-duration)), trace.WithAttributes(attrs...))
	if status != 0 {
		span.SetStatus(codes.Error, "exit")
	}
	span.End(trace.WithTimestamp(end))
	return nil
}

func validStageCounts(c StageCounts) bool {
	for _, n := range []int{c.Requests, c.Candidates, c.CacheHits, c.BuildsStarted, c.BuildsPassed, c.BuildsRegistered} {
		if n < 0 || n > 1_000_000 {
			return false
		}
	}
	return true
}

func allowedStage(stage string) bool {
	switch stage {
	case "profile", "inventory", "door", "query", "site_probe", "rank", "reference_fetch", "contained_agent", "tool_test", "conform_lint", "approval_wait", "register", "call", "discover", "build":
		return true
	}
	return false
}

func allowedDoor(door string) bool {
	switch door {
	case "", "search", "toolbox", "registry", "site", "api", "cli", "mcp", "channel", "browser", "inventory":
		return true
	}
	return false
}
