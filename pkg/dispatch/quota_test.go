package dispatch

import (
	"github.com/qiangli/yoke/pkg/llmbudget"
	"math"
	"testing"
	"time"
)

func TestFleetQuotaJoin(t *testing.T) {
	now := time.Unix(100, 0)
	reset := now.Add(time.Hour)
	h := .7
	n := 2
	rows := []llmbudget.QuotaRow{{Account: "other"}, {Account: "plan", Window: "5h", Lane: llmbudget.LaneSubscription, Headroom: &h, ResetAt: &reset, SuggestedWorkers: &n}}
	q := Join(now, rows, []llmbudget.AccountForecast{{Account: "plan", Window: "5h", ResetAt: reset, BurnRate: 20, TokensPerPercent: 2, CompletedCycles: 3}})
	a := q.For("plan")
	if a.Status != "measured" || a.Lane != "subscription" || *a.Headroom != h || *a.SuggestedWorkers != 2 || math.Abs(*a.Surplus-60) > 1e-9 || !a.ResetAt.Equal(reset) {
		t.Fatal(a)
	}
	if b := q.For("missing"); b.Status != "unmeasured" || b.Headroom != nil || b.Surplus != nil {
		t.Fatal(b)
	}
	rows[1].Stale = true
	if b := Join(now, rows, nil).For("plan"); b.Headroom != nil {
		t.Fatal(b)
	}
}
