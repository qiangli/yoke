//go:build aix

package telemetry

import "context"

func StartInvocation(context.Context, string, string) func(int) { return func(int) {} }
func BeginInvocation(ctx context.Context, command, verb string) (context.Context, func(int)) {
	return ctx, func(int) {}
}

func EstimateFor(command, verb, stage, door string) (DurationEstimate, bool, error) {
	rows, err := ReadHistory()
	if err != nil {
		return DurationEstimate{}, false, err
	}
	var matching []HistoryRecord
	for _, row := range rows {
		if row.Command == command && row.Verb == verb && row.Stage == stage && row.Door == door {
			matching = append(matching, row)
		}
	}
	est, ok := Estimate(matching)
	return est, ok, nil
}
