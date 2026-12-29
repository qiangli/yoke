package feedback_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feedback"
)

func writeSpool(t *testing.T, lines []map[string]any) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	var buf bytes.Buffer
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(append(b, '\n'))
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func span(cmd, verb string, exit int, anomaly bool) map[string]any {
	return map[string]any{
		"_time": time.Now().UTC().Format(time.RFC3339Nano), "cmd_name": cmd, "cmd_verb": verb,
		"duration_ms": 10, "cmd_exit_code": exit, "run_anomaly": anomaly,
	}
}

func outboxRecords(t *testing.T, home string) []feedback.Record {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(home, "feedback", "outbox"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []feedback.Record
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(home, "feedback", "outbox", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var r feedback.Record
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func TestSweepTelemetryFilesFailuresAndAnomaliesOncePerHour(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	spool := writeSpool(t, []map[string]any{
		span("apps", "list", 1, false), span("apps", "list", 1, false), span("apps", "list", 1, false),
		span("apps", "show", 0, true), span("apps", "show", 0, true), span("apps", "show", 0, true),
		span("apps", "status", 0, false),
	})
	t.Setenv("BASHY_OTEL_SPOOL", spool)

	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatalf("sweep: %v (%s)", err, stderr.String())
	}
	records := outboxRecords(t, home)
	if len(records) != 2 {
		t.Fatalf("records = %+v, want exactly 2", records)
	}
	verbs := map[string]bool{}
	for _, r := range records {
		if r.Class != "otel" {
			t.Fatalf("record class = %q, want otel: %+v", r.Class, r)
		}
		verbs[r.Verb] = true
	}
	if !verbs["apps list exit-1"] || !verbs["apps show anomaly"] {
		t.Fatalf("record verbs = %v, want apps list exit-1 and apps show anomaly", verbs)
	}
	// A second sweep inside the hour does nothing.
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatal(err)
	}
	records = outboxRecords(t, home)
	if len(records) != 2 {
		t.Fatalf("records after second sweep = %+v, want 2", records)
	}
	for _, r := range records {
		if r.Count != 1 {
			t.Fatalf("record count = %d, want 1 (no re-file within hour): %+v", r.Count, r)
		}
	}
}

func TestSweepTelemetryCleanSpoolFilesNone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	t.Setenv("BASHY_OTEL_SPOOL", writeSpool(t, []map[string]any{span("apps", "list", 0, false)}))
	if err := feedback.SweepTelemetry(&bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if records := outboxRecords(t, home); len(records) != 0 {
		t.Fatalf("records = %+v, want none for clean spool", records)
	}
}

func TestSweepTelemetryReadErrorFailsLoud(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	t.Setenv("BASHY_OTEL_SPOOL", t.TempDir()) // a directory: read must fail
	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err == nil || stderr.Len() == 0 {
		t.Fatalf("sweep err = %v, stderr = %q, want loud failure", err, stderr.String())
	}
}

// Sprint 996, story 3e618b65: exit 75 (EX_TEMPFAIL, try again later) is no
// failure, like SIGPIPE (141) already is not — a new computer must not treat
// its own transient retries as a defect to raise with the person.
func TestSweepTelemetryIgnoresTempfail(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	t.Setenv("BASHY_OTEL_SPOOL", writeSpool(t, []map[string]any{
		span("apps", "list", 75, false), span("apps", "list", 75, false), span("apps", "list", 75, false),
	}))
	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatalf("sweep: %v (%s)", err, stderr.String())
	}
	if records := outboxRecords(t, home); len(records) != 0 {
		t.Fatalf("records = %+v, want none for exit 75 alone", records)
	}
}

// A real failure next to try-again-later exits still files, and 75 is not
// just folded into the failure's dominant exit code.
func TestSweepTelemetryStillFilesRealFailureNextToTempfail(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	t.Setenv("BASHY_OTEL_SPOOL", writeSpool(t, []map[string]any{
		span("apps", "list", 75, false), span("apps", "list", 75, false),
		span("apps", "list", 75, false), span("apps", "list", 75, false),
		span("apps", "list", 1, false), span("apps", "list", 1, false), span("apps", "list", 1, false),
	}))
	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatalf("sweep: %v (%s)", err, stderr.String())
	}
	records := outboxRecords(t, home)
	if len(records) != 1 {
		t.Fatalf("records = %+v, want exactly 1", records)
	}
	if records[0].Verb != "apps list exit-1" {
		t.Fatalf("record verb = %q, want apps list exit-1 (75 must not count toward failures or the dominant exit)", records[0].Verb)
	}
}

func TestSweepTelemetryCountsOnlySpansSinceLastSweep(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	lastSweep := time.Now().Add(-2 * time.Hour).UTC()
	old := func(cmd, verb string, exit int) map[string]any {
		s := span(cmd, verb, exit, false)
		s["_time"] = lastSweep.Add(-time.Hour).Format(time.RFC3339Nano)
		return s
	}
	// Failures recorded before the previous sweep were already filed (or
	// fixed since); a later sweep must not count them again.
	spool := writeSpool(t, []map[string]any{
		old("apps", "list", 1), old("apps", "list", 1), old("apps", "list", 1),
	})
	t.Setenv("BASHY_OTEL_SPOOL", spool)
	stampDir := filepath.Join(home, "feedback")
	if err := os.MkdirAll(stampDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stampDir, "telemetry-sweep"), []byte(lastSweep.Format(time.RFC3339Nano)), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatalf("sweep: %v (%s)", err, stderr.String())
	}
	if records := outboxRecords(t, home); len(records) != 0 {
		t.Fatalf("records = %+v, want none for spans older than the last sweep", records)
	}
}

// todo e33fb643: a caller-cancelled read (SIGPIPE, 141) is not a failure, and
// a lone p90 outlier among healthy runs is not a defect; neither is filed.
func TestSweepTelemetryIgnoresSigpipeAndLoneOutliers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	lines := []map[string]any{
		span("todo", "list", 141, false), span("todo", "list", 141, false), span("todo", "list", 141, false),
		span("sprint", "status", 141, true), span("sprint", "status", 141, true), span("sprint", "status", 141, true),
	}
	for i := 0; i < 9; i++ {
		lines = append(lines, span("skills", "", 0, false))
	}
	lines = append(lines, span("skills", "", 0, true))
	t.Setenv("BASHY_OTEL_SPOOL", writeSpool(t, lines))
	var stderr bytes.Buffer
	if err := feedback.SweepTelemetry(&stderr); err != nil {
		t.Fatalf("sweep: %v (%s)", err, stderr.String())
	}
	if records := outboxRecords(t, home); len(records) != 0 {
		t.Fatalf("records = %+v, want none", records)
	}
}
