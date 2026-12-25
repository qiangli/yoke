package feedback_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/feedback/feedbackwire"
	"github.com/qiangli/yoke/pkg/fleet/cloudboxfake"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

func isolatedDrain(t *testing.T, home string) {
	t.Helper()
	t.Chdir(home)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, "todo"))
}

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

func TestDrainFilesLocalTodoAndCountsNewBatch(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"accepted":1}`)
	}))
	defer server.Close()
	client := feedback.Client{BaseURL: server.URL, Token: "test", HTTP: server.Client()}
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	for want := 1; want <= 2; want++ {
		feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
		if err := feedback.Drain(t.Context(), client); err != nil {
			t.Fatal(err)
		}
		items, err := store.List()
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 1 || issue.Seen(store, items[0]) != want || items[0].Origin != "feedback:feedback" {
			t.Fatalf("after drain %d: store = %s, items = %+v", want, store.Dir(), items)
		}
	}
	if requests.Load() != 2 {
		t.Fatalf("hub calls = %d, want 2", requests.Load())
	}
}

func TestDrainFilesWithoutHubCredentialsOnce(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	for _, verb := range []string{"bashy app", "bashy other", "bashy app"} {
		feedback.Capture(nil, verb, nil, 2, "exit", "invalid argument")
		if err := feedback.Drain(t.Context(), feedback.Client{}); err != nil {
			t.Fatal(err)
		}
	}
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	// A recurrence is tallied on the host and leaves the record's file as
	// written, so the count is read through issue.Seen.
	seen := func() []int {
		t.Helper()
		items, err := store.List()
		if err != nil || len(items) != 2 {
			t.Fatalf("local filing without hub = %+v, error = %v", items, err)
		}
		out := []int{issue.Seen(store, items[0]), issue.Seen(store, items[1])}
		slices.Sort(out)
		for _, item := range items {
			if !strings.HasPrefix(item.Body, "seen 1 times") {
				t.Fatalf("a recurrence rewrote the record: %q", item.Body)
			}
		}
		return out
	}
	if got := seen(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("local counts = %v, want 1 and 2", got)
	}
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	if err := feedback.Drain(t.Context(), feedback.Client{}); err != nil {
		t.Fatal(err)
	}
	if got := seen(); !slices.Equal(got, []int{1, 3}) {
		t.Fatalf("repeated outbox record counts = %v, want 1 and 3", got)
	}
}

func TestDrainRemovesOrphanLocalMarker(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	if err := feedback.Drain(t.Context(), feedback.Client{}); err != nil {
		t.Fatal(err)
	}
	frozen := filepath.Join(home, "feedback", "outbox", "pending")
	entries, err := os.ReadDir(frozen)
	if err != nil {
		t.Fatal(err)
	}
	var marker string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".local") {
			marker = filepath.Join(frozen, entry.Name())
			if err := os.Remove(strings.TrimSuffix(marker, ".local") + ".json"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if marker == "" {
		t.Fatal("local marker missing")
	}
	if err := feedback.Drain(t.Context(), feedback.Client{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("orphan marker remains: %v", err)
	}
}

func TestDrainRetriesWithoutDoubleCounting(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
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
	feedback.Capture(nil, "bashy second", nil, 2, "exit", "different argument")
	if err := feedback.Drain(t.Context(), client); err != nil || attempts.Load() != 1 {
		t.Fatalf("new capture during backoff = %v, attempts = %d", err, attempts.Load())
	}
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.List()
	if err != nil || len(items) != 2 {
		t.Fatalf("local items during backoff = %+v, error = %v", items, err)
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
	status(t, "on\npending: 0\nsent: 3\n")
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
	if len(result.Items) != 2 {
		t.Fatalf("aggregated feedback = %+v", result)
	}
}

func TestDrainOffAndUnauthorized(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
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
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	items, err := store.List()
	// The capture above ran while feedback was on, so it was filed at
	// capture time (intake files when captured); turning feedback off
	// afterwards stops the hub drain, it does not un-file that item.
	if err != nil || len(items) != 1 {
		t.Fatalf("off local items = %d, error = %v", len(items), err)
	}
	cmd = feedback.NewFeedbackCmd()
	cmd.SetArgs([]string{"on"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if err := feedback.Drain(t.Context(), client); err == nil || err.Error() != "feedback hub returned HTTP 401" {
		t.Fatalf("unauthorized drain = %v", err)
	}
	status(t, "on\npending: 1\nsent: 0\n")
	items, err = store.List()
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Body, "seen 1 times") {
		t.Fatalf("local filing after failed send = %+v, error = %v", items, err)
	}
}

func TestDrainBatchesByRecordsAndBytes(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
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

// A captured failure belongs to the host, not to the repository the command
// happened to run in: draining inside a repository must leave its todo store,
// and so its working tree, untouched.
func TestDrainInsideARepositoryFilesToTheHostStore(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, "todo"))
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	inRepo, _, err := todo.ResolveStore(reporter, false, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if inRepo.Sub != todo.RepoSub {
		t.Fatalf("setup: the default store here is %s, want the repository store", inRepo.Dir())
	}
	host, _, err := todo.ResolveStore(reporter, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	if err := feedback.Drain(t.Context(), feedback.Client{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inRepo.Dir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the repository todo store %s was written (err=%v)", inRepo.Dir(), err)
	}
	items, err := host.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Origin != "feedback:feedback" {
		t.Fatalf("host store %s = %+v, want the one feedback record", host.Dir(), items)
	}
}

// A captured report keeps the flag name in its text, so the reader sees which
// flag was refused — and never the operand value (todo 8b2f9be8755f).
func TestCapturedReportKeepsTheFlagName(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	feedback.Capture(nil, "bashy tool", []string{"--transform", "privatevalue"}, 2, "flag-wish", "unknown flag")
	items, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || !strings.Contains(items[0].Title, "--transform") ||
		!strings.Contains(items[0].Title, "unknown flag") || strings.Contains(items[0].Title, "privatevalue") {
		t.Fatalf("report title = %+v", items)
	}
}
