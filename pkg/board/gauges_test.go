package board

import (
	"bytes"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/steward"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGaugeReadings(t *testing.T) {
	h, stale := .4, .1
	b := &Board{GeneratedAt: time.Now(), Resources: &resources.System{Host: "private-host", CPU: resources.CPU{UsagePercent: 75}, Memory: resources.Memory{UsedPercent: 90, Pressure: "high"}, Disks: []resources.Disk{{UsedPercent: 12}, {Mount: filepath.Join(t.TempDir(), "private"), UsedPercent: 96}}}, Utilization: &resources.Utilization{Capacity: resources.Capacity{Busy: 1, Idle: 3}}, Runs: []Run{{Blocked: true, Label: "terminal text"}}}
	b.dashboard.quota = []llmbudget.QuotaRow{{Configured: true, Account: "private-host", Headroom: &h, Status: "throttled"}, {Configured: true, Stale: true, Headroom: &stale}}
	b.dashboard.duties = []steward.DutyRun{{ExitStatus: 1}}
	b.dashboard.ages = []int64{30}
	b.Trip.Failed = []string{"private message"}
	b.Panels = []PanelView{resourcePanel().Build(b), quotaPanel().Build(b), {ID: "work", Columns: []string{"id", "stage", "age_seconds"}, Rows: [][]string{{"123", "submitted", "120"}, {"#1", "blocked"}}}}
	got, err := evaluateGauges(b, gaugeTable)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]float64{"utilization": 25, "cpu": 75, "memory": 10, "disk": 4, "fuel": 40, "resources": 2, "throttled": 1, "review": 1, "blocked": 1, "decisions": 1, "failed": 1, "duties": 1, "runs": 1} {
		t.Run(id, func(t *testing.T) {
			for _, g := range got {
				if g.ID == id {
					if id == "review" && g.Text != "oldest 2m" {
						t.Fatal(g.Text)
					}
					if g.Value == nil || *g.Value != want || g.Level == "" || g.Command == "" || g.Detail == "" || (id != "cpu" && id != "utilization" && g.Level == "ok") {
						t.Fatalf("%+v", g)
					}
					return
				}
			}
			t.Fatal("missing")
		})
	}
	if _, err := evaluateGauges(b, []byte("- {cue: typo}")); err == nil {
		t.Fatal("accepted unknown cue")
	}
	dir := t.TempDir()
	t.Setenv("BASHY_STEWARD_DIR", dir)
	b.Gauges = got
	path := filepath.Join(dir, "gauges.json")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(path)
	if err := b.WriteGauges(); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(path)
	data, err := os.ReadFile(path)
	var f GaugeFile
	if err != nil || os.SameFile(before, after) || after.Mode().Perm() != 0600 || json.Unmarshal(data, &f) != nil || f.SchemaVersion != "bashy-gauges-v1" || !f.GeneratedAt.Equal(b.GeneratedAt) || len(f.Gauges) != len(got) {
		t.Fatalf("snapshot: %s %v", data, err)
	}
	for _, s := range []string{"private", "/home/", "terminal", "message", "<", `\u003c`} {
		if bytes.Contains(data, []byte(s)) {
			t.Fatal(s)
		}
	}
}

func TestGaugeCommandAndDashboard(t *testing.T) {
	t.Setenv("BASHY_STEWARD_DIR", t.TempDir())
	var out bytes.Buffer
	cmd := NewStewardCommand(nil, emptySources())
	cmd.SetArgs([]string{"gauges", "--json"})
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var file GaugeFile
	if err := json.Unmarshal(out.Bytes(), &file); err != nil || len(file.Gauges) == 0 {
		t.Fatal(err, out.String())
	}
	out.Reset()
	cmd.SetArgs([]string{"dashboard", "--expand", "gauges,ready", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var b Board
	if err := json.Unmarshal(out.Bytes(), &b); err != nil || len(b.Gauges) != len(file.Gauges) {
		t.Fatal(err, out.String())
	}
	for _, p := range b.Panels {
		if p.ID == "gauges" && len(p.Rows) == len(file.Gauges) {
			return
		}
	}
	t.Fatal("missing panel")
}

func TestPanelGaugeEntries(t *testing.T) {
	closed, cost := 7, 1.25
	b := &Board{Trip: Trip{ClosedToday: &closed, CostUSD: &cost}, Panels: []PanelView{
		{ID: "sessions", Columns: []string{"state", "age_seconds"}, Rows: [][]string{{"stalled", "660"}, {"working", "9"}}},
		{ID: "ready", Columns: []string{"contained"}, Rows: [][]string{{"true"}, {"false"}}},
	}}
	b.dashboard.ages = []int64{90, 240}
	check := func(id string, value float64, level, text string) {
		t.Helper()
		gs, err := evaluateGauges(b, gaugeTable)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range gs {
			if g.ID == id {
				if g.Value == nil || *g.Value != value || g.Level != level || g.Text != text {
					t.Errorf("%s: %+v", id, g)
				}
				return
			}
		}
		t.Errorf("missing %s", id)
	}
	check("decisions", 2, "alert", "oldest 4m")
	// One finished sprint is not confirmed in the installed build: the warning says so (Sprint 968).
	check("ready", 1, "warning", "1 finished, not confirmed in your installed build · bashy sprint ready")
	check("flat-tire", 1, "alert", "oldest 11m")
	check("odometer", 7, "ok", "Model cost $1.25")
	b.dashboard.ages = nil
	b.Panels[0].Rows = nil
	b.Panels[1].Rows = b.Panels[1].Rows[:1]
	check("ready", 1, "notice", "")
	check("decisions", 0, "ok", "")
	check("flat-tire", 0, "ok", "")
}

func TestOnlySprintRefreshesPageTime(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_STEWARD_DIR", dir)
	now := time.Now().UTC()
	b := Board{GeneratedAt: now}
	if err := b.WriteGauges(); err != nil {
		t.Fatal(err)
	}
	if f, err := readGaugeFile(dir); err != nil || f.PageAt != nil {
		t.Fatal("headless duty marked a page reading", err)
	}
	if err := b.WritePageGauges(); err != nil {
		t.Fatal(err)
	}
	b.GeneratedAt = now.Add(time.Minute)
	if err := b.WriteGauges(); err != nil {
		t.Fatal(err)
	}
	if f, err := readGaugeFile(dir); err != nil || f.PageAt == nil || !f.PageAt.Equal(now) || !f.GeneratedAt.Equal(b.GeneratedAt) {
		t.Fatal("duty changed page timestamp", err)
	}
}
