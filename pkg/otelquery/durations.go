package otelquery

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/telemetry"
	"github.com/spf13/cobra"
)

// BoardDurations is installed by weave, which owns the board format and
// already depends on otelquery via the fleet and resource readers.
var BoardDurations func(excludeSprint int64) ([]DurationSample, int, error)

type DurationSample struct {
	Key map[string]string
	MS  int64
}

type DurationRow struct {
	Key     map[string]string `json:"key"`
	Runs    int               `json:"runs"`
	P50MS   int64             `json:"p50_ms,omitempty"`
	P90MS   int64             `json:"p90_ms,omitempty"`
	Status  string            `json:"status"`
	Closest map[string]string `json:"closest,omitempty"`
}

var durationKeys = []string{"source", "kind", "repo", "size", "agent", "band", "venue", "outcome"}

func durationKeyText(key map[string]string) string {
	var pairs []string
	for _, k := range durationKeys {
		if v, ok := key[k]; ok {
			pairs = append(pairs, k+"="+v)
		}
	}
	return strings.Join(pairs, ",")
}

func measuredDuration(key map[string]string, values []int64) DurationRow {
	// Same nearest-rank convention as telemetry.Estimate.
	slices.Sort(values)
	n := len(values)
	return DurationRow{Key: key, Status: "measured", Runs: n, P50MS: values[(n-1)/2], P90MS: values[(9*n+9)/10-1]}
}

// LookupDuration never substitutes a near match for a measurement.
// Compare only requested dimensions and break ties lexicographically.
func LookupDuration(samples []DurationSample, key map[string]string) DurationRow {
	var values []int64
	best := len(key) + 1
	result := DurationRow{Key: key, Status: "no history"}
	for _, sample := range samples {
		distance := 0
		for k, v := range key {
			if v != sample.Key[k] {
				distance++
			}
		}
		if distance == 0 {
			values = append(values, sample.MS)
			continue
		}
		if len(values) > 0 || distance > best {
			continue
		}
		near := map[string]string{}
		for k := range key {
			near[k] = sample.Key[k]
		}
		if distance < best || durationKeyText(near) < durationKeyText(result.Closest) {
			result.Closest = near
			best = distance
		}
	}
	if len(values) > 0 {
		return measuredDuration(key, values)
	}
	return result
}

// Weave runs are sparse compared with command invocations. Scan up to
// 64 MiB of local spool and decode only the approved weave.run dimensions.
func weaveDurations() ([]DurationSample, error) {
	f, err := os.Open(telemetry.SpoolPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil, err
	}
	const bound = 64 << 20
	r := io.NewSectionReader(f, max(0, stat.Size()-bound), bound)
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	var out []DurationSample
	for sc.Scan() {
		if !bytes.Contains(sc.Bytes(), []byte("weave.run")) {
			continue
		}
		var record struct {
			Name                              string `json:"_msg"`
			MS                                int64  `json:"duration_ms"`
			Kind, Repo, Agent, Venue, Outcome string
			Size, Band                        json.Number
		}
		if json.Unmarshal(sc.Bytes(), &record) != nil || record.Name != "weave.run" || record.MS <= 0 {
			continue
		}
		key := map[string]string{"source": "weave.run", "kind": record.Kind, "repo": record.Repo, "size": record.Size.String(), "agent": record.Agent, "band": record.Band.String(), "venue": record.Venue, "outcome": record.Outcome}
		if key["size"] == "0" {
			key["size"] = "unknown"
		}
		for k, v := range key {
			key[k] = telemetry.PlanningLabel(v)
		}
		out = append(out, DurationSample{Key: key, MS: record.MS})
	}
	return out, sc.Err()
}

func durationRows(samples []DurationSample, by []string) []DurationRow {
	type group struct {
		key    map[string]string
		values []int64
	}
	groups := map[string]*group{}
	for _, sample := range samples {
		key := map[string]string{}
		for _, k := range by {
			key[k] = sample.Key[k]
		}
		name := durationKeyText(key)
		if groups[name] == nil {
			groups[name] = &group{key: key}
		}
		groups[name].values = append(groups[name].values, sample.MS)
	}
	rows := make([]DurationRow, 0, len(groups))
	for _, g := range groups {
		rows = append(rows, measuredDuration(g.key, g.values))
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Runs != rows[j].Runs {
			return rows[i].Runs > rows[j].Runs
		}
		return durationKeyText(rows[i].Key) < durationKeyText(rows[j].Key)
	})
	return rows
}

func durationsCmd(opts *Options) *cobra.Command {
	var by []string
	var key map[string]string
	var limit int
	cmd := &cobra.Command{
		Use:   "durations",
		Short: "Measure story claim through submission and local weave runs",
		Long:  "Measure elapsed time from initial claim to submission, attributed to the last claimant. Excludes story intervals under 60 seconds. Includes up to 128 recent sprint cards with completed stories and the newest 64 MiB of local weave.run spans. Use --by source to separate these populations. Missing dimensions are unknown.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if limit < 1 || limit > 1000 {
				return fmt.Errorf("--limit must be 1..1000")
			}
			if len(by) == 0 {
				return fmt.Errorf("--by needs at least one dimension")
			}
			for _, k := range by {
				if !slices.Contains(durationKeys, k) {
					return fmt.Errorf("unknown dimension %q", k)
				}
			}
			for k, v := range key {
				if !slices.Contains(durationKeys, k) || v != telemetry.PlanningLabel(v) {
					return fmt.Errorf("invalid --key dimension or value")
				}
			}
			samples, err := weaveDurations()
			if err != nil {
				return err
			}
			dropped := 0
			if BoardDurations != nil {
				var board []DurationSample
				board, dropped, err = BoardDurations(0)
				if err != nil {
					return err
				}
				samples = append(samples, board...)
			}
			var rows []DurationRow
			if len(key) > 0 {
				rows = []DurationRow{LookupDuration(samples, key)}
			} else {
				rows = durationRows(samples, by)
			}
			total := len(rows)
			rows = rows[:min(total, limit)]
			w := cmd.OutOrStdout()
			status := "measured"
			if len(rows) == 0 || rows[0].Runs == 0 {
				status = "no history"
			}
			if opts.JSON {
				return json.NewEncoder(w).Encode(map[string]any{"schema_version": "bashy-durations-v1", "status": status, "rows": rows, "total_keys": total, "dropped_short_stories": dropped})
			}
			if dropped > 0 {
				fmt.Fprintf(w, "Dropped %d story intervals under 60s\n", dropped)
			}
			if len(rows) == 0 {
				fmt.Fprintln(w, status)
			}
			for _, row := range rows {
				if row.Runs == 0 {
					closest := durationKeyText(row.Closest)
					if closest == "" {
						closest = "none"
					}
					fmt.Fprintf(w, "%s: no history; closest: %s\n", durationKeyText(row.Key), closest)
					continue
				}
				fmt.Fprintf(w, "%s  runs=%d p50=%s p90=%s\n", durationKeyText(row.Key), row.Runs,
					time.Duration(row.P50MS)*time.Millisecond, time.Duration(row.P90MS)*time.Millisecond)
			}
			if total > len(rows) {
				fmt.Fprintf(w, "showing %d of %d keys\n", len(rows), total)
			}
			return nil
		}}
	cmd.Flags().StringSliceVar(&by, "by", durationKeys, "group by comma-separated dimensions")
	cmd.Flags().StringToStringVar(&key, "key", nil, "look up a single key instead of grouping, e.g. kind=feature,size=3")
	cmd.Flags().IntVar(&limit, "limit", 100, "maximum groups (1..1000)")
	return cmd
}
