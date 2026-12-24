package board

import (
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/weave"
)

func gaugesOf(t *testing.T, b *Board) map[string]Gauge {
	t.Helper()
	got, err := evaluateGauges(b, gaugeTable)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Gauge{}
	for _, g := range got {
		byID[g.ID] = g
	}
	return byID
}

func f64(v float64) *float64 { return &v }
func intPtr(v int) *int      { return &v }

// A stat that warns or has no reading says why, and names the command that
// fixes it (Sprint 968). Before: "Ready for test" drew an orange 0 with no
// words, because 26 finished sprints outside the installed build were none of
// the count; "Quota left" said only "Unavailable"; and "Closed today" said
// "Model cost unavailable" on a host where no model cost is recorded at all.
func TestGaugesSayWhy(t *testing.T) {
	// Two sprints are in the installed build; 26 finished ones are not
	// confirmed in it. The count is 2 and the warning says what the 26 are.
	ready := &Board{GeneratedAt: time.Now(), ready: []weave.ReadySprint{{ID: 970, Contained: true}, {ID: 969, Contained: true}}}
	for id := int64(968); id > 968-26; id-- {
		ready.ready = append(ready.ready, weave.ReadySprint{ID: id, Missing: []string{"195b6bf9"}})
	}
	ready.Panels = []PanelView{readyPanel().Build(ready)}
	if g := gaugesOf(t, ready)["ready"]; g.Value == nil || *g.Value != 2 || g.Level != "warning" ||
		g.Text != "26 finished, not confirmed in your installed build · bashy sprint ready" {
		t.Fatalf("ready: %+v", g)
	}
	// Every sprint confirmed: one awaits the test, a notice with nothing to explain.
	clean := &Board{GeneratedAt: time.Now(), ready: []weave.ReadySprint{{ID: 970, Contained: true}}}
	clean.Panels = []PanelView{readyPanel().Build(clean)}
	if g := gaugesOf(t, clean)["ready"]; g.Level != "notice" || g.Text != "" {
		t.Fatalf("ready, all confirmed: %+v", g)
	}

	// Quota left: no account, stale readings, and no reading yet.
	quota := func(rows ...llmbudget.QuotaRow) *Board {
		b := &Board{GeneratedAt: time.Now()}
		b.dashboard.quota = rows
		b.Panels = []PanelView{quotaPanel().Build(b)}
		return b
	}
	headroom := .4
	for _, c := range []struct {
		name string
		b    *Board
		want string
	}{
		{"no account", quota(llmbudget.QuotaRow{Configured: false, Headroom: &headroom}), "No account is configured · bashy model quota enable"},
		{"stale", quota(llmbudget.QuotaRow{Configured: true, Stale: true, Headroom: &headroom}), "Readings are stale · bashy model quota --refresh"},
		{"no reading yet", quota(llmbudget.QuotaRow{Configured: true}), "No reading yet · bashy model quota --refresh"},
	} {
		if g := gaugesOf(t, c.b)["fuel"]; g.Value != nil || g.Text != c.want {
			t.Fatalf("fuel, %s: %+v", c.name, g)
		}
	}

	// Closed today: a day with no model cost says nothing about cost; a cost
	// is shown; a telemetry stack that did not answer is named with its fix.
	day := &Board{GeneratedAt: time.Now(), Trip: Trip{ClosedToday: intPtr(43)}}
	if g := gaugesOf(t, day)["odometer"]; g.Text != "" {
		t.Fatalf("no cost to show must say nothing about cost: %+v", g)
	}
	day.Trip.CostUSD = f64(1.234)
	if g := gaugesOf(t, day)["odometer"]; g.Text != "Model cost $1.23" {
		t.Fatalf("a cost is shown: %+v", g)
	}
	day.Trip = Trip{ClosedToday: intPtr(43), CostMissing: "the telemetry stack is not answering"}
	if g := gaugesOf(t, day)["odometer"]; g.Text != "Model cost: the telemetry stack is not answering · bashy otel serve" {
		t.Fatalf("telemetry down: %+v", g)
	}
}

// A telemetry stack that is not running is not "no cost today": the trip
// record keeps the reason, so the gauge can name the command that fixes it.
func TestCollectTripSaysWhenTelemetryIsDown(t *testing.T) {
	t.Setenv("BASHY_OTEL_QUERY_URL", "http://127.0.0.1:9")
	now := time.Now()
	b := &Board{Todos: []Todo{{Status: "done", Closed: &now}}}
	trip := CollectTrip(t.Context(), b, now)
	if trip.ClosedToday == nil || *trip.ClosedToday != 1 || trip.CostUSD != nil || trip.CostMissing == "" {
		t.Fatalf("trip: %+v", trip)
	}
}
