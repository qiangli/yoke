package llmbudget

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// UtilizationCycle is a read-only projection of the forecast journal. A
// window with snapshots but no completed cycle has a nil Peak.
type UtilizationCycle struct {
	Account, Window string
	Start, Reset    time.Time
	Peak            *float64
	Agents          map[string]bool
	IdleMinutes     *float64
}

// RecordIdleInterval records a bounded watch observation in the same
// locked, compacted journal as quota samples. Only identity and times enter it.
func RecordIdleInterval(ctx context.Context, start, end time.Time, agents map[string]string) error {
	if !end.After(start) || len(agents) == 0 {
		return nil
	}
	var rows []forecastRecord
	for agent, account := range agents {
		if agent == "" || account == "" {
			continue
		}
		rows = append(rows, forecastRecord{Kind: "idle_pending", Key: "idle:" + recordKey(account, agent, start, end), At: end, WindowStart: start, Agent: agent, Account: account})
	}
	if len(rows) == 0 {
		return nil
	}
	forecastMu.Lock()
	defer forecastMu.Unlock()
	path := forecastPath()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	lock, err := acquireMeter(ctx, path+".lock")
	if err != nil {
		return err
	}
	defer lock.Release()
	return appendForecast(path, rows)
}

// ReadUtilizationCycles never ingests, probes or refreshes the forecast.
// Agent attribution is confined to the historical cycle. Current catalog
// bindings can have changed, and a shared or ambiguous actor is not evidence.
func ReadUtilizationCycles() []UtilizationCycle {
	rows := loadForecast(forecastPath())
	type key struct{ account, window string }
	windows := map[key]bool{}
	var cycles []UtilizationCycle
	var idle, usage []forecastRecord
	seen := map[string]bool{}
	for _, r := range rows {
		k := key{r.Account, r.Window}
		switch r.Kind {
		case "usage", "usage_hour":
			usage = append(usage, r)
		case "idle_pending":
			idle = append(idle, r)
		case "snapshot", "cycle":
			if _, ok := windows[k]; !ok {
				windows[k] = false
			}
			if r.Kind != "cycle" || !r.ResetAt.After(r.CycleStart) || r.CycleStart.IsZero() || r.Peak <= 0 {
				continue
			}
			id := recordKey(r.Account, r.Window, r.ResetAt.UTC())
			if seen[id] {
				continue
			}
			seen[id] = true
			windows[k] = true
			cycles = append(cycles, UtilizationCycle{Account: r.Account, Window: r.Window, Start: r.CycleStart, Reset: r.ResetAt, Peak: &r.Peak})
		}
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].WindowStart.Before(idle[j].WindowStart) })
	for i := range cycles {
		c := &cycles[i]
		accounts := map[string]string{}
		for _, r := range usage {
			if r.Agent == "" || r.Agent == "owner" || r.At.Before(c.Start) || !r.At.Before(c.Reset) {
				continue
			}
			if a, ok := accounts[r.Agent]; ok && a != r.Account {
				accounts[r.Agent] = ""
			} else {
				accounts[r.Agent] = r.Account
			}
		}
		c.Agents = map[string]bool{}
		for agent, account := range accounts {
			if account == c.Account {
				c.Agents[agent] = true
			}
		}
		// Union overlapping observers per agent. Clip a sample crossing a reset
		// to the part that belongs to this cycle.
		last := map[string]time.Time{}
		var total time.Duration
		for _, r := range idle {
			if r.Account != c.Account || r.WindowStart.IsZero() || r.Agent == "" {
				continue
			}
			start, end := r.WindowStart, r.At
			if start.Before(c.Start) {
				start = c.Start
			}
			if start.Before(last[r.Agent]) {
				start = last[r.Agent]
			}
			if end.After(c.Reset) {
				end = c.Reset
			}
			if start.Before(end) {
				total += end.Sub(start)
				last[r.Agent] = end
			}
		}
		if total > 0 {
			minutes := total.Minutes()
			c.IdleMinutes = &minutes
		}
	}
	for k, complete := range windows {
		if !complete {
			cycles = append(cycles, UtilizationCycle{Account: k.account, Window: k.window})
		}
	}
	sort.Slice(cycles, func(i, j int) bool {
		a, b := cycles[i], cycles[j]
		if a.Account != b.Account {
			return a.Account < b.Account
		}
		if a.Window != b.Window {
			return a.Window < b.Window
		}
		return a.Reset.Before(b.Reset)
	})
	return cycles
}
