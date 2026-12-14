package otelquery

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/policy/coord"
	"github.com/qiangli/yoke/pkg/principal"
)

func TestHoldsQuery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_COORD_DIR", dir)
	run := func(args ...string) string {
		t.Helper()
		var b bytes.Buffer
		c := NewCommand()
		c.SetOut(&b)
		c.SetArgs(append([]string{"query", "holds"}, args...))
		if err := c.Execute(); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := run(); !strings.Contains(got, "no history") {
		t.Fatal(got)
	}
	who := principal.Ref{Name: "agent-a", Episode: "first"}
	if _, err := coord.AcquireResource(dir, "qa-slot", who, "private intent", false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := coord.ReleaseResource(dir, "qa-slot", who); err != nil {
		t.Fatal(err)
	}
	got := run("--json", "--since", "1h")
	var report struct {
		Rows []struct {
			Resource    string
			Holds       int
			HoldMS      int64 `json:"hold_ms"`
			Utilization float64
		}
	}
	if err := json.Unmarshal([]byte(got), &report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "private") || len(report.Rows) != 1 || report.Rows[0].Resource != "name:qa-slot" || report.Rows[0].Holds != 1 || report.Rows[0].HoldMS < 5 || report.Rows[0].Utilization <= 0 {
		t.Fatal(got)
	}
	if got := run("--resource", "other"); !strings.Contains(got, "no history") || !strings.Contains(got, "closest: name:qa-slot") {
		t.Fatal(got)
	}
}

func TestHoldsWindow(t *testing.T) {
	now := time.Now()
	holds := []coord.Hold{
		{Resource: "name:qa", Holder: "a", Start: now.Add(-2 * time.Hour), End: now.Add(-45 * time.Minute), Wait: time.Minute},
		{Resource: "name:qa", Holder: "b", Start: now.Add(-15 * time.Minute), End: now, Wait: time.Minute, Active: true},
	}
	row := summarizeHolds(holds, now, time.Hour, "qa").Rows[0]
	if row.Holds != 2 || row.Utilization != 0.5 || row.HoldMS != 1800000 || row.WaitMS != 60000 || row.LatestHolder != "b" || !row.Active {
		t.Fatalf("%+v", row)
	}
}
