package otelquery

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/spf13/cobra"
)

type holdRow struct {
	Resource     string  `json:"resource"`
	Holds        int     `json:"holds"`
	HoldMS       int64   `json:"hold_ms"`
	WaitMS       int64   `json:"wait_ms"`
	Utilization  float64 `json:"utilization"`
	LatestHolder string  `json:"latest_holder"`
	Active       bool    `json:"active"`
	held, wait   time.Duration
	last         time.Time
}

type holdReport struct {
	Schema   string    `json:"schema_version"`
	WindowMS int64     `json:"window_ms"`
	Rows     []holdRow `json:"rows"`
	Message  string    `json:"message,omitempty"`
}

func summarizeHolds(holds []coord.Hold, now time.Time, since time.Duration, resource string) holdReport {
	report := holdReport{Schema: "bashy-holds-v1", WindowMS: since.Milliseconds(), Rows: []holdRow{}}
	from := now.Add(-since)
	byName := map[string]holdRow{}
	for _, h := range holds {
		start, end := h.Start, h.End
		if start.Before(from) {
			start = from
		}
		if end.After(now) {
			end = now
		}
		if !end.After(start) {
			continue
		}
		row := byName[h.Resource]
		row.Resource = h.Resource
		row.Holds++
		row.held += end.Sub(start)
		row.wait += max(0, min(h.Wait, h.Start.Sub(from)))
		if end.After(row.last) {
			row.LatestHolder, row.Active, row.last = h.Holder, h.Active, end
		}
		byName[h.Resource] = row
	}
	closest := ""
	for key, row := range byName {
		if resource != "" && resource != key && resource != coord.ParseRef(key).Name {
			if closerResource(resource, key, closest) {
				closest = key
			}
			continue
		}
		row.HoldMS, row.WaitMS = row.held.Milliseconds(), row.wait.Milliseconds()
		row.Utilization = float64(row.held) / float64(since)
		report.Rows = append(report.Rows, row)
	}
	sort.Slice(report.Rows, func(i, j int) bool { return report.Rows[i].Resource < report.Rows[j].Resource })
	if len(report.Rows) == 0 {
		report.Message = "no history"
		if closest != "" {
			report.Message += ", closest: " + closest
		}
	}
	if len(report.Rows) > 100 {
		report.Rows = report.Rows[:100]
		report.Message = "showing first 100 resources, narrow with --resource"
	}
	return report
}

// Prefer a matching kind, then a longer common name prefix. Ties are stable.
func closerResource(want, candidate, current string) bool {
	target := coord.ParseRef(want)
	score := func(key string) int {
		ref := coord.ParseRef(key)
		i := 0
		for i < len(ref.Name) && i < len(target.Name) && ref.Name[i] == target.Name[i] {
			i++
		}
		if ref.Kind == target.Kind {
			i += len(target.Name) + 1
		}
		return i
	}
	a, b := score(candidate), score(current)
	return current == "" || a > b || a == b && candidate < current
}

func holdsCmd(opts *Options) *cobra.Command {
	var since time.Duration
	var resource string
	cmd := &cobra.Command{
		Use: "holds", Short: "Show utilization and queue wait from local exclusive claims",
		Long: "Report named local claims, including live and up to 512 completed holds. Utilization is observed hold time divided by the window. Wait totals count granted tickets only. Both times are clipped to the window.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if since < time.Millisecond {
				return fmt.Errorf("--since must be at least 1ms")
			}
			holds, now, err := coord.HoldHistory(coord.DefaultDir())
			if err != nil {
				return err
			}
			report := summarizeHolds(holds, now, since, strings.TrimSpace(resource))
			out := cmd.OutOrStdout()
			if opts.JSON {
				return json.NewEncoder(out).Encode(report)
			}
			if report.Message != "" {
				fmt.Fprintln(out, report.Message)
			}
			if len(report.Rows) > 0 {
				fmt.Fprintf(out, "RESOURCE  HOLDS  HOLD_MS  WAIT_MS  UTILIZATION (%s)  LATEST_HOLDER  ACTIVE\n", since)
			}
			for _, r := range report.Rows {
				fmt.Fprintf(out, "%s  %d  %d  %d  %.4f%%  %s  %t\n", r.Resource, r.Holds, r.HoldMS, r.WaitMS, 100*r.Utilization, r.LatestHolder, r.Active)
			}
			return nil
		},
	}
	cmd.Flags().DurationVar(&since, "since", 24*time.Hour, "measurement window")
	cmd.Flags().StringVar(&resource, "resource", "", "filter by name or kind:name")
	return cmd
}
