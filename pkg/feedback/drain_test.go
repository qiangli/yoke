package feedback_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
)

func status(t *testing.T, want string) {
	t.Helper()
	var out bytes.Buffer
	cmd := feedback.NewFeedbackCmd()
	cmd.SetArgs([]string{"status"})
	cmd.SetOut(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != want {
		t.Fatalf("status = %q, want %q", got, want)
	}
}

func TestDrainRetriesWithoutDoubleCounting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	hub := cloudboxfake.New(t)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Simulate a 5xx after the hub committed the first batch.
		if attempts.Add(1) == 1 {
			reply := httptest.NewRecorder()
			hub.Master.Config.Handler.ServeHTTP(reply, r)
			if reply.Code != http.StatusOK {
				t.Errorf("fake rejected first batch: %s", reply.Body)
			}
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		hub.Master.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := feedback.Client{BaseURL: server.URL, Token: hub.AddOwner("reporter@example.test"), HTTP: server.Client()}
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	if err := feedback.Drain(t.Context(), client); err == nil {
		t.Fatal("expected 5xx")
	}
	status(t, "on\npending: 1\nsent: 0\n")
	if err := feedback.Drain(t.Context(), client); err != nil || attempts.Load() != 1 {
		t.Fatalf("drain during backoff = %v, attempts = %d", err, attempts.Load())
	}

	// Expire the persisted deadline without sleeping. Capture another
	// occurrence while the original payload is waiting for a retry.
	retryPath := filepath.Join(home, "feedback", "retry.json")
	raw, err := os.ReadFile(retryPath)
	if err != nil {
		t.Fatal(err)
	}
	var retry struct {
		After time.Time
		Delay time.Duration
	}
	if err := json.Unmarshal(raw, &retry); err != nil {
		t.Fatal(err)
	}
	if retry.Delay <= 0 {
		t.Fatal("retry delay not persisted")
	}
	retry.After = time.Now().Add(-time.Minute)
	raw, err = json.Marshal(retry)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(retryPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	if err := feedback.Drain(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	status(t, "on\npending: 0\nsent: 2\n")
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3", got)
	}
	admin := hub.AddToken("admin@example.test", feedbackwire.AdminScope)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, hub.URL()+feedbackwire.AdminPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := hub.Master.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result struct {
		Items []struct{ Count int }
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].Count != 3 {
		t.Fatalf("aggregated feedback = %+v", result)
	}
}

func TestDrainOffAndUnauthorized(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("BASHY_FEEDBACK", "")
	hub := cloudboxfake.New(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		hub.Master.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := feedback.Client{BaseURL: server.URL, Token: "invalid", HTTP: server.Client()}
	feedback.Capture(io.Discard, "bashy app", nil, 2, "exit", "invalid argument")

	t.Setenv("BASHY_FEEDBACK", "off")
	if err := feedback.Drain(t.Context(), client); err != nil || requests.Load() != 0 {
		t.Fatalf("off drain = %v, requests = %d", err, requests.Load())
	}
	t.Setenv("BASHY_FEEDBACK", "")
	cmd := feedback.NewFeedbackCmd()
	cmd.SetArgs([]string{"off"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := feedback.Drain(t.Context(), client); err != nil || requests.Load() != 0 {
		t.Fatalf("file off drain = %v, requests = %d", err, requests.Load())
	}
	status(t, "off\npending: 1\nsent: 0\n")
	cmd = feedback.NewFeedbackCmd()
	cmd.SetArgs([]string{"on"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := feedback.Drain(t.Context(), client); err == nil || err.Error() != "feedback hub returned HTTP 401" {
		t.Fatalf("unauthorized drain = %v", err)
	}
	status(t, "on\npending: 1\nsent: 0\n")
}

func TestDrainBatchesByRecordsAndBytes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	outbox := filepath.Join(home, "feedback", "outbox")
	if err := os.MkdirAll(outbox, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const total = feedbackwire.MaxRecords + 5
	for i := range total {
		record := feedback.Record{
			Schema: feedback.Schema, Signature: fmt.Sprintf("%016x", i),
			Verb: "bashy app", Count: 1, FirstSeen: now, LastSeen: now,
		}
		if i < 4 {
			_, _, record.Cause = feedback.Redact(record.Verb, nil, strings.Repeat("x ", 4096))
		}
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outbox, record.Signature+".json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	hub := cloudboxfake.New(t)
	batchCounts := make(chan int, total)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		var batch feedbackwire.Batch
		if err != nil || json.Unmarshal(body, &batch) != nil || len(body) > feedbackwire.MaxBody ||
			len(batch.Records) == 0 || len(batch.Records) > feedbackwire.MaxRecords {
			t.Errorf("invalid batch: %d bytes, %d records, read error %v", len(body), len(batch.Records), err)
			http.Error(w, "invalid batch", http.StatusBadRequest)
			return
		}
		batchCounts <- len(batch.Records)
		r.Body = io.NopCloser(bytes.NewReader(body))
		hub.Master.Config.Handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	client := feedback.Client{BaseURL: server.URL, Token: hub.AddOwner("reporter@example.test"), HTTP: server.Client()}
	if err := feedback.Drain(t.Context(), client); err != nil {
		t.Fatal(err)
	}
	close(batchCounts)
	var counts []int
	for count := range batchCounts {
		counts = append(counts, count)
	}
	if len(counts) != 3 || counts[0] >= 4 || counts[1] != feedbackwire.MaxRecords || counts[0]+counts[1]+counts[2] != total {
		t.Fatalf("batch sizes = %v", counts)
	}
	status(t, fmt.Sprintf("on\npending: 0\nsent: %d\n", total))
}
