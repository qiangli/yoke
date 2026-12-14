package resources

import (
	"bytes"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/llmbudget"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUtilizationHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := NewUtilizationCommand(nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"--history"}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if out := run(); !strings.Contains(out, "no history") {
		t.Fatal(out)
	}
	write("quota/forecast-history.jsonl", `{"kind":"snapshot","account":"plan","window":"week","at":"2026-10-02T00:00:00Z"}
{"kind":"cycle","account":"plan","window":"5h","cycle_start":"2026-10-02T00:00:00Z","reset_at":"2026-10-02T05:00:00Z","peak_used_percent":40}
{"kind":"idle_pending","account":"plan","agent":"worker","window_start":"2026-10-01T23:59:00Z","at":"2026-10-02T00:02:00Z"}
{"kind":"idle_pending","account":"plan","agent":"worker","window_start":"2026-10-02T00:01:00Z","at":"2026-10-02T00:03:00Z"}
{"kind":"usage_hour","account":"plan","agent":"worker","at":"2026-10-02T02:00:00Z"}
`)
	write("sprint/queue.json", `{"stories":[{"id":1,"thread":[
 {"kind":"system","at":"2026-10-02T00:00:00Z","body":"linked story abcdef123456 to goal two"},
 {"kind":"system","at":"2026-10-02T00:01:00Z","body":"worker claimed story first"},
 {"kind":"submit","at":"2026-10-02T00:10:00Z","body":"worker submitted story first for merge/closure"},
 {"kind":"decision","at":"2026-10-02T00:11:00Z","body":"reviewer accepted story first: tests"},
 {"kind":"system","at":"2026-10-02T00:15:00Z","body":"worker claimed story abcdef12"},
 {"kind":"decision","at":"2026-10-02T00:20:00Z","body":"worker submitted story abcdef12 for merge/closure"},
 {"kind":"decision","at":"2026-10-02T00:21:00Z","body":"reviewer accepted story abcdef12"},
 {"kind":"decision","at":"2026-10-02T00:22:00Z","body":"reviewer accepted story abcdef12"},
 {"kind":"submit","at":"2026-10-02T00:23:00Z","body":"other submitted story third"},
 {"kind":"decision","at":"2026-10-02T00:24:00Z","body":"reviewer accepted story third"},
 {"kind":"submit","at":"2026-10-02T01:00:00Z","body":"worker submitted story last"},
 {"kind":"decision","at":"2026-10-02T05:00:00Z","body":"reviewer accepted story last"}
 ]}]}`)
	var report struct {
		Windows []map[string]any `json:"windows"`
	}
	data := run("--json")
	if err := json.Unmarshal([]byte(data), &report); err != nil || len(report.Windows) != 2 {
		t.Fatal(data, err)
	}
	for _, r := range report.Windows {
		if r["window"] == "week" {
			if r["status"] != "no history" || r["unused_percent"] != nil || r["idle_while_pending_minutes"] != nil || r["accepted_per_quota_percent"] != nil {
				t.Fatal(r)
			}
		} else if r["unused_percent"] != 60.0 || r["idle_while_pending_minutes"] != 3.0 || r["unclaimed_gap_minutes"] != 5.0 || r["accepted_per_quota_percent"] != .05 || r["sources"] == nil {
			t.Fatal(r)
		}
	}
	if out := run(); !strings.Contains(out, "forecast-history") || !strings.Contains(out, "sprint threads") || !strings.Contains(out, "no history") {
		t.Fatal(out)
	}
}

func TestUtilizationWatchHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	dir := filepath.Join(home, "quota")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "forecast-history.jsonl"), []byte(`{"kind":"cycle","account":"plan","window":"5h","cycle_start":"2026-10-02T00:00:00Z","reset_at":"2026-10-02T05:00:00Z","peak_used_percent":40}
`), 0600); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
	reading := func(minute int, account string) *Utilization {
		agent := IdleAgent{Name: "worker"}
		agent.Quota.Account = account
		return &Utilization{Verdict: VerdictUnderUtilized, GeneratedAt: at.Add(time.Duration(minute) * time.Minute), Assignments: []Assignment{{Agent: agent}}}
	}
	prev := reading(0, "plan")
	for _, curr := range []*Utilization{reading(1, "plan"), reading(5, "plan"), reading(6, "other")} {
		if err := recordWatchInterval(t.Context(), prev, curr, time.Minute); err != nil {
			t.Fatal(err)
		}
		prev = curr
	}
	cycles := llmbudget.ReadUtilizationCycles()
	if len(cycles) != 1 || cycles[0].IdleMinutes == nil || *cycles[0].IdleMinutes != 1 {
		t.Fatal(cycles)
	}
}
