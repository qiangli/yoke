package resources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"time"

	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/weave"
)

type historyWindow struct {
	Account  string            `json:"account"`
	Window   string            `json:"window"`
	Status   string            `json:"status"`
	Start    time.Time         `json:"start,omitzero"`
	Reset    time.Time         `json:"reset_at,omitzero"`
	Unused   *float64          `json:"unused_percent"`
	Idle     *float64          `json:"idle_while_pending_minutes"`
	Gap      *float64          `json:"unclaimed_gap_minutes"`
	Accepted *int              `json:"attributed_acceptances"`
	Rate     *float64          `json:"accepted_per_quota_percent"`
	Sources  map[string]string `json:"sources"`
}
type historyReport struct {
	Schema  string          `json:"schema_version"`
	Status  string          `json:"status"`
	Windows []historyWindow `json:"windows"`
}

func readUtilizationHistory() (historyReport, error) {
	report := historyReport{Schema: "bashy-utilization-history-v1", Status: "no history", Windows: []historyWindow{}}
	cycles := llmbudget.ReadUtilizationCycles()
	if len(cycles) == 0 {
		return report, nil
	}
	events, err := weave.ReadUtilizationEvents()
	if err != nil {
		return report, err
	}
	for _, c := range cycles {
		w := historyWindow{Account: c.Account, Window: c.Window, Start: c.Start, Reset: c.Reset, Status: "no history", Idle: c.IdleMinutes, Sources: map[string]string{
			"unused_percent": "no history", "idle_while_pending_minutes": "no history", "unclaimed_gap_minutes": "no history", "accepted_per_quota_percent": "no history", "attributed_acceptances": "no history",
		}}
		if c.Peak != nil {
			w.Status = "completed"
			report.Status = "completed"
			unused := math.Max(0, 100-*c.Peak)
			w.Unused = &unused
			w.Sources["unused_percent"] = "forecast-history cycle, 100 minus observed peak"
			if w.Idle != nil {
				w.Sources["idle_while_pending_minutes"] = "forecast-history, consecutive utilization --watch samples (agent-minutes)"
			}
			var accepted int
			var gap time.Duration
			for _, e := range events {
				if !c.Agents[e.Agent] {
					continue
				}
				if e.GapStart.IsZero() {
					if !e.At.Before(c.Start) && e.At.Before(c.Reset) {
						accepted++
					}
					continue
				}
				start, end := e.GapStart, e.At
				if start.Before(c.Start) {
					start = c.Start
				}
				if end.After(c.Reset) {
					end = c.Reset
				}
				if end.After(start) {
					gap += end.Sub(start)
				}
			}
			if accepted > 0 {
				w.Accepted = &accepted
				rate := float64(accepted) / *c.Peak
				w.Rate = &rate
				w.Sources["attributed_acceptances"] = "sprint threads, accepted submissions by agents with unique forecast-history account usage in cycle"
				w.Sources["accepted_per_quota_percent"] = "attributed acceptances / forecast-history cycle peak"
			}
			if gap > 0 {
				minutes := gap.Minutes()
				w.Gap = &minutes
				w.Sources["unclaimed_gap_minutes"] = "sprint threads, unclaimed time before next linked claim (proxy only)"
			}
		}
		report.Windows = append(report.Windows, w)
	}
	return report, nil
}
func renderHistory(out io.Writer, jsonOut bool) error {
	r, err := readUtilizationHistory()
	if err != nil {
		return err
	}
	if jsonOut {
		return json.NewEncoder(out).Encode(r)
	}
	if len(r.Windows) == 0 {
		_, err = fmt.Fprintln(out, "no history (forecast-history)")
		return err
	}
	for _, w := range r.Windows {
		if w.Unused == nil {
			fmt.Fprintf(out, "%s %s: no history (forecast-history)\n", w.Account, w.Window)
			continue
		}
		fmt.Fprintf(out, "%s %s reset %s\n", w.Account, w.Window, w.Reset.UTC().Format(time.RFC3339))
		for _, v := range []struct {
			key   string
			value *float64
		}{
			{"unused_percent", w.Unused}, {"idle_while_pending_minutes", w.Idle}, {"unclaimed_gap_minutes", w.Gap}, {"accepted_per_quota_percent", w.Rate},
		} {
			if v.value == nil {
				fmt.Fprintf(out, "  %s: no history\n", v.key)
			} else {
				fmt.Fprintf(out, "  %s: %.6g (%s)\n", v.key, *v.value, w.Sources[v.key])
			}
		}
		if w.Accepted != nil {
			fmt.Fprintf(out, "  attributed_acceptances: %d (%s)\n", *w.Accepted, w.Sources["attributed_acceptances"])
		}
	}
	return nil
}

// Record only consecutive observations of the same assignable agent and
// account. A stalled watcher or a transition cannot establish an interval.
func recordWatchInterval(ctx context.Context, prev, cur *Utilization, interval time.Duration) error {
	if prev == nil || !prev.UnderUtilized() || !cur.UnderUtilized() || cur.GeneratedAt.Sub(prev.GeneratedAt) > 2*interval {
		return nil
	}
	before := map[string]string{}
	for _, p := range prev.Assignments {
		before[p.Agent.Name] = p.Agent.Quota.Account
	}
	steady := map[string]string{}
	for _, p := range cur.Assignments {
		if a := p.Agent.Quota.Account; a != "" && before[p.Agent.Name] == a {
			steady[p.Agent.Name] = a
		}
	}
	return llmbudget.RecordIdleInterval(ctx, prev.GeneratedAt, cur.GeneratedAt, steady)
}
