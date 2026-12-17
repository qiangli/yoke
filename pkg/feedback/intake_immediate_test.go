package feedback_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/bus"
	"github.com/qiangli/yoke/pkg/feedback"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

func hostStore(t *testing.T) *issue.Store {
	t.Helper()
	reporter, err := bus.ResolveAuthoredActor("")
	if err != nil {
		t.Fatal(err)
	}
	store, _, err := todo.ResolveStore(reporter, false, true, "")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestCaptureFilesImmediatelyWithoutDrain(t *testing.T) {
	home := t.TempDir()
	isolatedDrain(t, home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_FEEDBACK", "")
	// No Drain and no inbox delivery is run in this test.
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	store := hostStore(t)
	items, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Origin != "feedback:feedback" {
		t.Fatalf("host store after capture = %+v, want one feedback:feedback item", items)
	}
	// A second capture of the same failure adds no second file.
	before, _ := filepath.Glob(filepath.Join(store.Dir(), "*.md"))
	feedback.Capture(nil, "bashy app", nil, 2, "exit", "invalid argument")
	items, err = store.List()
	if err != nil {
		t.Fatal(err)
	}
	after, _ := filepath.Glob(filepath.Join(store.Dir(), "*.md"))
	if len(items) != 1 || len(after) != len(before) || len(after) != 1 {
		t.Fatalf("second capture: items=%+v files before=%v after=%v", items, before, after)
	}
	if issue.Seen(store, items[0]) != 2 {
		t.Fatalf("seen = %d, want 2 (repeat tallied, no second file)", issue.Seen(store, items[0]))
	}
	// The outbox record is still there for the hub; capture changed no
	// exit status (it returns nothing and its output is only the notice).
	if _, err := os.Stat(filepath.Join(home, "feedback", "outbox")); err != nil {
		t.Fatalf("outbox missing after capture: %v", err)
	}
	if !strings.Contains(items[0].Body, "bashy app") {
		t.Fatalf("item body does not name the verb: %q", items[0].Body)
	}
}
