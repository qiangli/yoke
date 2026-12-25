package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Whoever reads a pool lease can end that session.
func TestPoolLeaseNotPrinted(t *testing.T) {
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("WEAVE_CONDUCTOR", "planner")
	if out, code := runSprint(t, "add", "loop"); code != 0 {
		t.Fatal(out)
	}
	dir, err := sprintStoreDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		s.PoolLease, s.RetainedPoolLeases = "SECRET-A", []string{"SECRET-B"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"show", "1", "--json"}, {"show", "1"}, {"board", "--json"}, {"board", "--json", "--brief"}, {"board"},
		{"status", "1", "--json"}, {"list", "--json"}, {"agenda", "1", "--json"}, {"next", "1", "--json"},
	} {
		if out, _ := runSprint(t, args...); strings.Contains(out, "SECRET") {
			t.Errorf("sprint %v prints a pool lease", args)
		}
	}
	if s, err := sprintOwnerSnapshot(1); err != nil || s.PoolLease != "SECRET-A" {
		t.Fatal("printing changed the store", err)
	}
	info, err := os.Stat(filepath.Join(dir, "queue.json"))
	if err != nil || os.PathSeparator == '/' && info.Mode().Perm() != 0o600 {
		t.Fatalf("queue.json: %v %v", info.Mode(), err)
	}
}
