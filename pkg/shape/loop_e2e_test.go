package shape

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/issue"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
	"github.com/qiangli/yoke/pkg/todo"
)

// TestAutonomousLoopEndToEnd is the Sprint 851 / 848 S9 sandbox run of the
// self-repair loop on one host, with a fake owner and no network:
//
//	signal (panic, OTel anomaly) -> feedback.Capture -> drain -> issue.File
//	-> triage -> host autonomy router (auto) -> one weave fix item whose brief
//	asks for research, a root cause, workaround first and the smallest fix;
//	the fix lands (todo done); the same panic recurs -> the todo reopens as
//	"recurred after fix" and is not queued twice; no question reaches the
//	owner at any step.
//
// The idea-feed half of the loop is covered by bashy examples/research tests
// (spike for a matching open defect, parked otherwise, same URL once).
func TestAutonomousLoopEndToEnd(t *testing.T) {
	previousRoute := issue.Route
	t.Cleanup(func() { issue.Route = previousRoute })
	// The production adapter (bashy internal/agentos store_dispatch.go) raises
	// triage for new and reopened reports; mirror it here.
	issue.Route = func(ctx context.Context, filed issue.Filed, report issue.Issue) error {
		if !filed.Created && !filed.Reopened {
			return nil
		}
		_, err := ask.RaiseTriageApp(ctx, report.App, filed.ID, report.Text, report.Kind, "", report.Labels)
		return err
	}

	home := t.TempDir()
	bashyHome := filepath.Join(home, ".bashy")
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("BASHY_HOME", bashyHome)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(bashyHome, "todo"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(bashyHome, "room"))
	t.Setenv(ask.DirEnv, filepath.Join(bashyHome, "ask"))
	t.Setenv("BASHY_PRINCIPAL", "fake-owner")
	t.Setenv("BASHY_FEEDBACK", "")
	for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "BASHY_INSTANCE", "BASHY_SPRINT", "WEAVE_AGENT", "WEAVE_STORY"} {
		t.Setenv(key, "")
	}
	if err := shapestate.SetAuto(bashyHome, true); err != nil {
		t.Fatal(err)
	}
	if err := shapestate.WriteAutonomy(bashyHome, shapestate.AutonomyLevel{App: BashyKind, Level: LevelAuto, By: "fake-owner"}); err != nil {
		t.Fatal(err)
	}
	repo := forkFixtureRepo(t, filepath.Join(src.SrcDir(bashyHome), "github.com", "dhnt", "bashy"), false)
	commitForkFixture(t, repo, "initial", map[string]string{"README": "fixture"})

	drain := func() {
		t.Helper()
		// No hub credentials: local filing (and routing) still runs.
		_ = feedback.Drain(t.Context(), feedback.Client{})
	}
	store, err := todo.UserStore("")
	if err != nil {
		t.Fatal(err)
	}
	sourceTodos := func() []*issue.Issue {
		t.Helper()
		items, err := store.List()
		if err != nil {
			t.Fatal(err)
		}
		var out []*issue.Issue
		for _, it := range items {
			if slices.Contains(it.Labels, issue.BashySourceLabel) {
				out = append(out, it)
			}
		}
		return out
	}

	// 1. Heal: a front-door panic is captured, filed and routed to a fix.
	feedback.Capture(nil, "deploy", nil, 2, "panic", "*errors.errorString agentos.Dispatch main.run")
	drain()
	panics := sourceTodos()
	if len(panics) != 1 {
		t.Fatalf("source todos after the panic = %d, want 1", len(panics))
	}
	panicTodo := panics[0]
	if panicTodo.Weave == 0 {
		t.Fatalf("panic todo was not queued as weave work at auto: %+v", panicTodo)
	}
	queue := readSourceQueue(t, bashyHome)
	if len(queue) != 1 || queue[0].Register != panicTodo.ID {
		t.Fatalf("queue after the panic = %+v", queue)
	}
	for _, want := range []string{"bashy research " + panicTodo.ID, "Find the root cause before changing code", "workaround first", "Pick the smallest sound fix"} {
		if !strings.Contains(queue[0].Body, want) {
			t.Errorf("fix brief missing %q", want)
		}
	}

	// 2. The fix lands, then the same panic recurs: the todo reopens as a
	// recurrence and is not queued a second time.
	if _, err := todo.SetStatus(store, panicTodo.ID, "done"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	feedback.Capture(nil, "deploy", nil, 2, "panic", "*errors.errorString agentos.Dispatch main.run")
	drain()
	again, err := store.Resolve(panicTodo.ID)
	if err != nil {
		t.Fatal(err)
	}
	if todo.IsClosed(again.Status) || !strings.Contains(again.Body, "recurred after fix") {
		t.Fatalf("recurrence did not reopen the todo: status=%q body=%q", again.Status, again.Body)
	}
	if queue := readSourceQueue(t, bashyHome); len(queue) != 1 {
		t.Fatalf("recurrence queued a second run: %+v", queue)
	}

	// 3. Learn: an OTel anomaly burst in the local span spool becomes its own
	// routed item (the collector is not involved). A lone p90 outlier is not a
	// defect signal (todo e33fb643): the sweep files only a burst of at least
	// three anomalous runs making up a quarter of the window.
	spool := filepath.Join(home, "spans.jsonl")
	var spans []byte
	for range 3 {
		line, _ := json.Marshal(map[string]any{
			"_time": time.Now().UTC().Format(time.RFC3339Nano), "cmd_name": "apps", "cmd_verb": "list",
			"duration_ms": 90000, "cmd_exit_code": 0, "run_anomaly": true,
		})
		spans = append(append(spans, line...), '\n')
	}
	if err := os.WriteFile(spool, spans, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_OTEL_SPOOL", spool)
	if err := feedback.SweepTelemetry(nil); err != nil {
		t.Fatal(err)
	}
	drain()
	if got := sourceTodos(); len(got) != 2 {
		t.Fatalf("source todos after the OTel anomaly = %d, want 2", len(got))
	}
	if queue := readSourceQueue(t, bashyHome); len(queue) != 2 {
		t.Fatalf("OTel anomaly was not queued as weave work: %+v", queue)
	}

	// 4. No routine question reached the fake owner at any step.
	cards, err := ask.ListApprovals()
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 0 {
		t.Fatalf("questions raised for the owner = %d, want 0: %+v", len(cards), cards)
	}
}

type sourceQueueItem struct {
	ID       int64
	Body     string
	Register string
}

func readSourceQueue(t *testing.T, bashyHome string) []sourceQueueItem {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(bashyHome, "weave", "*", "queue.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		return nil
	}
	if len(paths) != 1 {
		t.Fatalf("weave queues = %v, want one", paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	var q struct{ Items []sourceQueueItem }
	if err := json.Unmarshal(data, &q); err != nil {
		t.Fatal(err)
	}
	return q.Items
}
