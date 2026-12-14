package otelquery

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDurationQueryFixture(t *testing.T) {
	old := BoardDurations
	defer func() { BoardDurations = old }()
	BoardDurations = func(int64) ([]DurationSample, int, error) { return nil, 2, nil }
	path := filepath.Join(t.TempDir(), "fixture")
	t.Setenv("BASHY_OTEL_SPOOL", path)
	var data strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&data, "{\"_msg\":\"weave.run\",\"kind\":\"feature\",\"agent\":\"worker\",\"duration_ms\":%d,\"repo\":\"/path/private\",\"outcome\":\"done\"}\n", i*81667)
	}
	if err := os.WriteFile(path, []byte(data.String()), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := NewCommand()
		var out strings.Builder
		cmd.SetOut(&out)
		cmd.SetArgs(append([]string{"query", "durations", "--by", "kind,agent", "--json"}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	var result struct {
		Rows []struct {
			Runs int
			P50  int `json:"p50_ms"`
			P90  int `json:"p90_ms"`
		}
	}
	raw := run()
	if !strings.Contains(raw, `"dropped_short_stories":2`) || !strings.Contains(run("--json=false"), "Dropped 2 story intervals under 60s") {
		t.Fatal(raw)
	}
	if json.Unmarshal([]byte(raw), &result) != nil || len(result.Rows) != 1 || result.Rows[0].Runs != 10 || result.Rows[0].P50 != 408335 || result.Rows[0].P90 != 735003 {
		t.Fatal(raw)
	}
	if output := run("--json=false"); !strings.Contains(output, "p50=6m48.335s p90=12m15.003s") {
		t.Fatal(output)
	}
	if raw := run("--key", "kind=bug,agent=worker"); !strings.Contains(raw, "no history") || !strings.Contains(raw, "closest") || !strings.Contains(raw, "feature") || strings.Contains(raw, "private") {
		t.Fatal(raw)
	}
}
