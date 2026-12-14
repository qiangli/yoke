// Package dispatch joins cached capacity readings for the board and sprint scheduler.
package dispatch

import (
	"context"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"math"
	"time"
)

// Reading keeps the tightest live headroom across windows. Surplus and
// weekly pace are percentage points. Nil means the evidence was absent.
type Reading struct {
	Account          string         `json:"account,omitempty"`
	Status           string         `json:"status"`
	Lane             llmbudget.Lane `json:"lane,omitempty"`
	Headroom         *float64       `json:"headroom,omitempty"`
	ResetAt          *time.Time     `json:"reset_at,omitempty"`
	Surplus          *float64       `json:"expiring_surplus,omitempty"`
	SuggestedWorkers *int           `json:"suggested_workers,omitempty"`
	WeeklyAhead      *float64       `json:"weekly_ahead,omitempty"`
}
type Accounts map[string]Reading

func (q Accounts) For(account string) Reading {
	if a, ok := q[account]; ok {
		return a
	}
	return Reading{Account: account, Status: "unmeasured"}
}
func Snapshot(ctx context.Context, now time.Time) Accounts {
	rows, _ := llmbudget.Quota(llmbudget.WithCachedSourcesOnly(ctx), llmbudget.QuotaOptions{Now: now, All: true})
	return Join(now, rows, llmbudget.CachedForecast(now))
}
func Join(now time.Time, rows []llmbudget.QuotaRow, forecasts []llmbudget.AccountForecast) Accounts {
	q := Accounts{}
	for _, r := range rows {
		if r.Account == "" {
			continue
		}
		a := q.For(r.Account)
		if r.Lane != "" {
			a.Lane = r.Lane
		}
		q[r.Account] = a
		if r.Stale || r.Headroom == nil || (r.ResetAt != nil && !r.ResetAt.After(now)) {
			continue
		}
		a.Status = "measured"
		if a.Headroom == nil || *r.Headroom < *a.Headroom {
			a.Headroom = r.Headroom
		}
		if n := r.SuggestedWorkers; n != nil && (a.SuggestedWorkers == nil || *n < *a.SuggestedWorkers) {
			a.SuggestedWorkers = n
		}
		if r.ResetAt != nil {
			hours := r.ResetAt.Sub(now).Hours()
			switch r.Window {
			case "week", "weekly", "7d", "168h":
				ahead := math.Max(0, 100*(hours/168-*r.Headroom))
				a.WeeklyAhead = &ahead
			}
			if a.ResetAt == nil || r.ResetAt.Before(*a.ResetAt) {
				a.ResetAt = r.ResetAt
				a.Surplus = nil
				for _, f := range forecasts {
					if f.Account == r.Account && f.Window == r.Window && f.ResetAt.Equal(*r.ResetAt) && f.CompletedCycles > 0 && f.TokensPerPercent > 0 && f.BurnRate > 0 {
						unused := math.Max(0, *r.Headroom*100-hours*f.BurnRate/f.TokensPerPercent)
						a.Surplus = &unused
						break
					}
				}
			}
		}
		q[r.Account] = a
	}
	return q
}
