package board

import (
	"context"
	"fmt"
	"time"

	"github.com/qiangli/yoke/pkg/otelquery"
	"github.com/qiangli/yoke/pkg/todo"
)

// Unknown readings stay null. A stopped telemetry stack is not a zero bill
// or a claim that no commands failed.
type Trip struct {
	ClosedToday *int     `json:"closed_today"`
	CostUSD     *float64 `json:"cost_usd"`
	Estimated   bool     `json:"estimated"`
	Failed      []string `json:"failed"`
	// CostMissing is set when the stack was asked for today's model cost and
	// did not answer. A day with no cost recorded leaves both it and CostUSD
	// empty: that is no cost to show, not a reading that is missing.
	CostMissing string `json:"cost_missing,omitempty"`
}

func CollectTrip(ctx context.Context, b *Board, now time.Time) Trip {
	var trip Trip
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if b != nil {
		count := 0
		for _, t := range b.Todos {
			if todo.IsClosed(t.Status) && t.Closed != nil && !t.Closed.Before(start) && !t.Closed.After(now) {
				count++
			}
		}
		trip.ClosedToday = &count
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	client := otelquery.NewClient("")
	// The instrument is a cumulative counter. Restrict the increase to this local day.
	query := fmt.Sprintf("sum(increase(ycode.llm.cost.dollars[%ds])) by (pricing_known)", max(1, int(now.Sub(start).Seconds())))
	if costs, _, err := client.Metrics(ctx, query); err == nil && len(costs) > 0 {
		var total float64
		for _, m := range costs {
			total += m.Value
			trip.Estimated = trip.Estimated || m.Labels["pricing_known"] != "true"
		}
		trip.CostUSD = &total
	} else if err != nil {
		trip.CostMissing = "the telemetry stack is not answering"
	}
	if failed, err := client.Failed(ctx, otelquery.Options{Since: time.Hour}); err == nil {
		trip.Failed = []string{}
		for _, item := range failed.Items {
			trip.Failed = append(trip.Failed, fmt.Sprintf("%s · exit %s × %d", item.Command, item.ExitCode, item.Count))
		}
	}
	return trip
}
