//go:build aix

package telemetry

import (
	"context"
	"time"
)

type StageCounts struct{ Requests, Candidates, CacheHits, BuildsStarted, BuildsPassed, BuildsRegistered int }

func StageContext(ctx context.Context) context.Context { return ctx }
func RecordStage(context.Context, string, string, string, string, time.Duration, int, bool, StageCounts) error {
	return nil
}
func RecordStageAt(context.Context, string, string, string, string, time.Duration, int, bool, StageCounts, time.Time) error {
	return nil
}
