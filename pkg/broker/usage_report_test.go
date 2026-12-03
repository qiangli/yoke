package broker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/usageledger"
)

func TestOfferUsageCursorRetriesClosedHours(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "audit.jsonl")
	hour := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	line := func(at time.Time, tool string) string {
		return fmt.Sprintf(`{"time":%q,"tool":%q,"unit":"call","units":1,"digest":"d","principal":"member:caller@example.test","offer_class":"tool"}`+"\n", at.Format(time.RFC3339), tool)
	}
	rows := line(hour, "sample") + line(hour, "") + line(hour.Add(time.Hour), "sample")
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan usageledger.Report, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report usageledger.Report
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			http.Error(w, "decode report", http.StatusBadRequest)
			return
		}
		requests <- report
		if len(requests) == 1 {
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(usageledger.ReportResult{Schema: usageledger.ReportResultSchema, Accepted: 1})
	}))
	defer srv.Close()
	reporter := usageReporter{client: usageledger.Client{BaseURL: srv.URL, Token: "test-token"}, host: "offer-host"}
	cursor := filepath.Join(home, "usage-ledger", "offerer.cursor")
	now := hour.Add(2*time.Hour + time.Minute)
	if _, err := reporter.flush(t.Context(), home, path, usageledger.SideOfferer, now, false); err == nil {
		t.Fatal("a failed report returned success")
	}
	if _, err := os.Stat(cursor); !os.IsNotExist(err) {
		t.Fatalf("cursor after failed report: %v", err)
	}
	result, err := reporter.flush(t.Context(), home, path, usageledger.SideOfferer, now, false)
	if err != nil || result.Accepted != 1 {
		t.Fatalf("retry: %+v, %v", result, err)
	}
	if data, err := os.ReadFile(cursor); err != nil || string(data) != hour.Format(time.RFC3339)+"\n" {
		t.Fatalf("cursor = %q, %v", data, err)
	}
	if result, err := reporter.flush(t.Context(), home, path, usageledger.SideOfferer, now, false); err != nil || result.Accepted != 0 {
		t.Fatalf("no new closed hours: %+v, %v", result, err)
	}
	if len(requests) != 2 {
		t.Fatalf("sent %d reports, want 2", len(requests))
	}
	for range 2 {
		report := <-requests
		if report.Side != usageledger.SideOfferer || report.ReporterHost != "offer-host" || len(report.Rows) != 1 {
			t.Fatalf("unexpected report: %+v", report)
		}
		row := report.Rows[0]
		if !row.Hour.Equal(hour) || row.Calls != 1 || row.Units != 1 || row.Host != "offer-host" ||
			row.Counterparty != "member:caller@example.test" || row.OfferClass != "tool" || row.Tool != "sample" {
			t.Fatalf("unexpected row: %+v", row)
		}
	}
}
