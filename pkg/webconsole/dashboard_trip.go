package webconsole

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/qiangli/yoke/pkg/otelquery"
	"github.com/qiangli/yoke/pkg/todo"
)

// Unknown readings stay null. A stopped telemetry stack is not a zero bill
// or a claim that no commands failed.
type dashboardTrip struct {
	ClosedToday *int     `json:"closed_today"`
	CostUSD     *float64 `json:"cost_usd"`
	Estimated   bool     `json:"estimated"`
	Failed      []string `json:"failed"`
}

func (s *server) handleDashboardTrip(w http.ResponseWriter, r *http.Request) {
	if !s.dashboardOwner(w, r) {
		return
	}
	var trip dashboardTrip
	// The cache includes completed sprints that the live overview hides.
	if b, _, err := s.boards.Get(r.Context(), s.opts.Ctx); err == nil {
		now := time.Now()
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		count := 0
		for _, t := range b.Todos {
			if todo.IsClosed(t.Status) && t.Closed != nil && !t.Closed.Before(start) && !t.Closed.After(now) {
				count++
			}
		}
		trip.ClosedToday = &count
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	client := otelquery.NewClient("")
	if costs, err := client.Cost(ctx, otelquery.Options{}); err == nil && len(costs.Metrics) > 0 {
		// Items is the top ten. Metrics retains all model series.
		var total float64
		for _, m := range costs.Metrics {
			total += m.Value
			trip.Estimated = trip.Estimated || m.Labels["pricing_known"] != "true"
		}
		trip.CostUSD = &total
	}
	if failed, err := client.Failed(ctx, otelquery.Options{Since: time.Hour}); err == nil {
		trip.Failed = []string{}
		for _, item := range failed.Items {
			trip.Failed = append(trip.Failed, fmt.Sprintf("%s · exit %s × %d", item.Command, item.ExitCode, item.Count))
		}
	}
	writeJSON(w, http.StatusOK, trip)
}
