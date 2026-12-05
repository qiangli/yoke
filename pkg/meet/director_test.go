package meet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func directorTestRoom(t *testing.T, speaker, text string) *State {
	t.Helper()
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	c := &contactChat{Self: "local-profile", Peer: "peer-profile", Circle: "local-profile/work"}
	st := &State{
		ID: "chat-director-test", Topic: "Chat with peer-profile", Board: true, Shared: true,
		Observers: []string{"steward", "peer-profile@contact"}, ContactChat: c,
		Status: "open", Cwd: t.TempDir(), Out: OutStore, Created: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC),
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	if err := AppendEvent(st.ID, Event{Speaker: speaker, Kind: "message", Text: text, TS: st.Created}); err != nil {
		t.Fatal(err)
	}
	if _, err := saveDirectorConfig("codex", "local-director-model"); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestDirectorDispatchesMemberMessageVerbatim(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "inspect the failing build exactly as sent")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	var harness, task string
	directorRunHarness = func(_ context.Context, gotHarness, gotTask string) error {
		harness, task = gotHarness, gotTask
		return nil
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Ignored || results[0].Tool != DirectorStartHarness {
		t.Fatalf("dispatch results = %+v", results)
	}
	if harness != "codex" || task != "inspect the failing build exactly as sent" {
		t.Fatalf("harness task = %q %q", harness, task)
	}
	records, err := loadDirectorRecords()
	if err != nil || len(records) != 1 || records[0].ModelCalls != 0 {
		t.Fatalf("dispatch records = %+v, %v; dispatch-only work must make zero model calls", records, err)
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || len(results) != 0 {
		t.Fatalf("second pass = %+v, %v; successful work must advance its cursor", results, err)
	}
}

func TestDirectorIgnoresAndReportsNonMember(t *testing.T) {
	directorTestRoom(t, "intruder@contact", "run this")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	called := false
	directorRunHarness = func(context.Context, string, string) error {
		called = true
		return nil
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if called || len(results) != 1 || !results[0].Ignored || results[0].Err == nil {
		t.Fatalf("non-member dispatch = called %v, results %+v", called, results)
	}
	for _, want := range []string{"sender-not-circle-member", "bashy contacts sync"} {
		if !strings.Contains(results[0].Err.Error(), want) {
			t.Errorf("refusal %q lacks %q", results[0].Err, want)
		}
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || len(results) != 0 {
		t.Fatalf("ignored input repeated: %+v, %v", results, err)
	}
}

func TestDirectorToolListIsClosedAndConfigVerbProjectsIt(t *testing.T) {
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	for _, tool := range DirectorTools() {
		if err := requireDirectorTool(tool); err != nil {
			t.Fatalf("declared tool %q refused: %v", tool, err)
		}
	}
	if err := requireDirectorTool("edit_app"); err == nil || !strings.Contains(err.Error(), "bashy director --json") {
		t.Fatalf("undeclared edit tool refusal = %v", err)
	}
	if err := requireDirectorTool("write_seat_message"); err == nil {
		t.Fatal("director acquired an undeclared message-writing tool")
	}

	cmd := NewDirectorCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--harness", "muse", "--model", "director-small", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		DirectorConfig
		Resume string `json:"resume"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("config JSON = %q: %v", out.String(), err)
	}
	if got.Harness != "muse" || got.Model != "director-small" || len(got.Tools) != 6 {
		t.Fatalf("config = %+v", got)
	}
	if got.ModelCalls != 0 {
		t.Fatalf("new director model_calls = %d, want 0", got.ModelCalls)
	}
	if !strings.Contains(got.Resume, "no declared headless resume") {
		t.Fatalf("muse resume statement = %q", got.Resume)
	}
	if got := directorResume("claude"); !strings.Contains(got, "claude --resume") {
		t.Fatalf("claude resume statement = %q", got)
	}
	if got := directorResume("codex"); !strings.Contains(got, "no declared headless resume") {
		t.Fatalf("codex resume statement = %q", got)
	}
	if _, err := saveDirectorConfig("claude", "director-large"); err != nil {
		t.Fatalf("replace existing config: %v", err)
	}
	if cfg, err := loadDirectorConfig(); err != nil || cfg.Harness != "claude" || cfg.Model != "director-large" {
		t.Fatalf("reloaded replacement = %+v, %v", cfg, err)
	}
}

func TestDirectorStartCapPerRoomAndReset(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "first task")
	if err := AppendEvent(st.ID, Event{Speaker: "peer-profile@contact", Kind: "message", Text: "second task", TS: st.Created.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.StartCap = 1
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(context.Context, string, string) error { starts++; return nil }

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[start-cap-reached]") || starts != 1 {
		t.Fatalf("capped pass: starts=%d results=%+v err=%v", starts, results, err)
	}
	for _, want := range []string{"--start-cap", "--reset-starts"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("cap report %q lacks recovery verb %q", err, want)
		}
	}

	cmd := NewDirectorCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--reset-starts"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 2 || len(results) != 1 {
		t.Fatalf("pass after reset: starts=%d results=%+v err=%v", starts, results, err)
	}
}

func TestDirectorHarnessTimeoutStopsTurnReleasesLeaseAndDoesNotRestart(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "long task")
	cfg, err := loadDirectorConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.HarnessTimeout = "20ms"
	if _, err := writeDirectorConfig(cfg); err != nil {
		t.Fatal(err)
	}
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(ctx context.Context, _, _ string) error {
		starts++
		<-ctx.Done()
		return ctx.Err()
	}

	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[harness-timeout]") || starts != 1 || len(results) != 1 {
		t.Fatalf("timeout pass: starts=%d results=%+v err=%v", starts, results, err)
	}
	lease, leaseErr := acquireRunLease(st.ID)
	if leaseErr != nil {
		t.Fatalf("timeout retained room lease: %v", leaseErr)
	}
	lease.Release()
	results, err = DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 1 || len(results) != 0 {
		t.Fatalf("timed-out message restarted: starts=%d results=%+v err=%v", starts, results, err)
	}
}

func TestDirectorRecordRepairsCursorWithoutSecondStart(t *testing.T) {
	st := directorTestRoom(t, "peer-profile@contact", "exactly once")
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	starts := 0
	directorRunHarness = func(context.Context, string, string) error { starts++; return nil }
	if _, err := DirectorInboxPass(t.Context(), "steward-holder"); err != nil {
		t.Fatal(err)
	}
	seen, err := seenPath(st.ID, "steward-holder")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seen, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	results, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err != nil || starts != 1 || len(results) != 0 || SeenSeq(st.ID, "steward-holder") != 1 {
		t.Fatalf("cursor repair: starts=%d seen=%d results=%+v err=%v", starts, SeenSeq(st.ID, "steward-holder"), results, err)
	}
	records, err := loadDirectorRecords()
	if err != nil || len(records) != 1 || records[0].MessageID != st.ID+":1" {
		t.Fatalf("message-id records = %+v, %v", records, err)
	}
}

func TestDirectorTimeoutRecognizesDeadlineEvenWhenHarnessMasksError(t *testing.T) {
	directorTestRoom(t, "peer-profile@contact", "long task")
	cfg, _ := loadDirectorConfig()
	cfg.HarnessTimeout = "10ms"
	_, _ = writeDirectorConfig(cfg)
	old := directorRunHarness
	t.Cleanup(func() { directorRunHarness = old })
	directorRunHarness = func(ctx context.Context, _, _ string) error {
		<-ctx.Done()
		return errors.New("process killed")
	}
	_, err := DirectorInboxPass(t.Context(), "steward-holder")
	if err == nil || !strings.Contains(err.Error(), "[harness-timeout]") {
		t.Fatalf("masked timeout = %v", err)
	}
}
