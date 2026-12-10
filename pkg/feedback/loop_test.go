package feedback

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/decision"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/testenv"
	"github.com/qiangli/yoke/pkg/todo"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "feedback-tests-")
	if err != nil {
		panic(err)
	}
	if err := testenv.IsolateHome(dir); err != nil {
		panic(err)
	}
	// The isolated home has no worker registrations. Use a local test principal.
	if err := os.Setenv("BASHY_PRINCIPAL", "feedback-test"); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestStatusLoop(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, "todo"))
	t.Setenv("BASHY_FEEDBACK", "")
	check := func(days int, counts []int, args ...string) {
		t.Helper()
		labels := []string{"items in", "reopened after fix", "closed", "median time to close (seconds)", "approvals by precedent", "approvals by agent", "approvals by person", "repeats asked of a person", "questions refused for shape", "unreadable rows"}
		keys := strings.Fields("items_in reopened_after_fix closed median_time_to_close_seconds approvals_by_precedent approvals_by_agent approvals_by_person repeats_asked_of_person questions_refused_for_shape unreadable_rows")
		cmd := append([]string{"status", "--loop"}, args...)
		want := fmt.Sprintf("on\npending: 0\nsent: 0\nloop (last %d days):\n", days)
		fields := map[string]int{}
		for i, n := range counts {
			want += fmt.Sprintf("%s: %d\n", labels[i], n)
			fields[keys[i]] = n
		}
		if got := command(t, cmd...); got != want {
			t.Fatalf("status = %q, want %q", got, want)
		}
		encoded, err := json.Marshal(map[string]any{"status": "on", "pending": 0, "sent": 0, "loop": fields})
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err := json.Unmarshal([]byte(command(t, append(cmd, "--json")...)), &got); err != nil {
			t.Fatal(err)
		}
		normalized, err := json.Marshal(got)
		if err != nil || string(normalized) != string(encoded) {
			t.Fatalf("json = %s, want %s", normalized, encoded)
		}
	}
	check(7, make([]int, 10))
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("empty status changed home: %v, %v", entries, err)
	}
	st, err := todo.UserStoreAt(home, todo.DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	at := func(hours int) time.Time { return now.Add(time.Duration(hours) * time.Hour) }
	closed := at(-2)
	for i, item := range []issue.Issue{
		{Origin: "feedback:cli", Created: at(-3), Closed: &closed},
		{Origin: "feedback:cli", Created: at(-5), Closed: &closed},
		{Origin: "feedback:cli", Created: at(-48), Body: "seen 9 times, last at " + now.Format(time.RFC3339) + "\nrecurred after fix at " + at(-36).Format(time.RFC3339) + "\n\nreport"},
		{Origin: "manual", Created: at(-3), Closed: &closed},
	} {
		item.Title = "fixture"
		item.Status = "todo"
		item.ID = fmt.Sprintf("fb-%d", i)
		if _, err := st.Save(&item); err != nil {
			t.Fatal(err)
		}
	}
	path, err := decision.Path()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	var journal strings.Builder
	journal.WriteString("{invalid\n")
	enc := json.NewEncoder(&journal)
	for _, row := range []decision.Record{
		{At: at(-2), Kind: "approval", Key: "old", Decider: decision.Decider{Kind: "person"}},
		{At: at(-240), Kind: "route", Key: "old"},
		{At: at(-3), Kind: "approval", Via: "precedent", Key: "within"},
		{At: at(-2), Kind: "answer", Key: "within", Decider: decision.Decider{Kind: "person"}},
		{At: at(-3), Kind: "approval", Via: "acp"},
		{At: at(-3), Kind: "approval", Via: "agent"},
		{At: at(-3), Kind: "approval", Decider: decision.Decider{Kind: "agent"}},
		{At: at(-2), Kind: "approval", Via: "question-refused", Decider: decision.Decider{Kind: "agent"}},
	} {
		if err := enc.Encode(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(journal.String()), 0600); err != nil {
		t.Fatal(err)
	}
	check(7, []int{3, 1, 2, 7200, 1, 3, 1, 2, 1, 1})
	check(1, []int{2, 0, 2, 7200, 1, 3, 1, 2, 1, 1}, "--days", "1")
}
