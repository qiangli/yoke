//go:build !aix

package telemetry

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// StartInvocation is the front-door hook for registered commands and skill
// scripts. Callers pass only command and verb identifiers; argv stays outside
// telemetry. The returned end function records the exit status and duration.
func StartInvocation(ctx context.Context, command, verb string) func(int) {
	_, end := BeginInvocation(ctx, command, verb)
	return end
}

// BeginInvocation also returns the trace context for child skill scripts.
func BeginInvocation(ctx context.Context, command, verb string) (context.Context, func(int)) {
	return beginInvocationAt(ctx, command, verb, time.Now)
}

func startInvocationAt(ctx context.Context, command, verb string, now func() time.Time) func(int) {
	_, end := beginInvocationAt(ctx, command, verb, now)
	return end
}

func beginInvocationAt(ctx context.Context, command, verb string, now func() time.Time) (context.Context, func(int)) {
	command = safeCommand(command)
	if !allowedVerb(verb) {
		verb = ""
	}
	started := now()
	ctx, span := otel.Tracer(instrumentationName).Start(ctx, "command "+command,
		trace.WithTimestamp(started), trace.WithAttributes(attribute.String("cmd.name", command), attribute.String("cmd.verb", verb)))
	if !span.IsRecording() {
		return ctx, func(int) { span.End() }
	}
	return ctx, func(status int) {
		ended := now()
		ms := ended.Sub(started).Milliseconds()
		span.SetAttributes(attribute.Int64("cmd.duration_ms", ms), attribute.Int("cmd.exit_code", status))
		if noteInvocation(command+"/"+verb, ms, status != 0) {
			span.SetAttributes(attribute.Bool("run.anomaly", true))
		}
		if status != 0 {
			span.SetStatus(codes.Error, "exit")
		}
		span.End(trace.WithTimestamp(ended))
	}
}

func allowedVerb(verb string) bool {
	switch verb {
	case "discover", "find", "search", "build", "run", "call", "add", "remove", "list", "check", "guide", "shape", "suggest", "stats", "history", "export", "show", "query", "status", "help", "test":
		return true
	}
	return false
}

// EstimateFor reads the existing local spool only when a caller asks for an
// estimate. No history lookup occurs on the command execution hot path.
func EstimateFor(command, verb, stage, door string) (DurationEstimate, bool, error) {
	rows, err := ReadHistory()
	if err != nil {
		return DurationEstimate{}, false, err
	}
	matching := make([]HistoryRecord, 0, 32)
	for _, row := range rows {
		if row.Command == command && row.Verb == verb && row.Stage == stage && row.Door == door {
			matching = append(matching, row)
		}
	}
	est, ok := Estimate(matching)
	return est, ok, nil
}
