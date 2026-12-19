package weave

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/bus"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// Gate host only. Both seats are fixtures, the driver and store are real.
func TestSprintHardStopSandbox(t *testing.T) {
	bin := os.Getenv("SPRINT_DRIVE_BASHY_BIN")
	if bin == "" || testing.Short() {
		t.Skip("gate host requires SPRINT_DRIVE_BASHY_BIN")
	}
	root := mustStoryRoot(t)
	home := scorecardEndFixture(t)
	t.Setenv("BASHY_COORD_DIR", filepath.Join(home, "coord"))
	t.Setenv("BASHY_AGENT", "Ada")
	seedLiveAgent(t, "Judge")
	st := todopkg.RepoStore(root)
	var ids []string
	for _, title := range []string{"accepted", "unfinished"} {
		it, err := todopkg.Add(st, title, "", "p1", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		todopkg.LinkSprint(it, 1)
		if len(ids) == 0 {
			it.Status = "done"
		}
		if _, err := st.Save(it); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	git("config", "user.name", "Sandbox")
	git("config", "user.email", "test@example.invalid")
	git("add", "docs/todo")
	git("commit", "-qm", "fixture")
	if out, code := runSprint(t, "track", "1"); code != 0 {
		t.Fatal(out)
	}
	dir, err := sprintStoreDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		if s.budgetSpent(time.Now()) {
			t.Fatal("legacy sprint expired")
		}
		s.Plan = &sprintPlan{Started: time.Now().Add(-time.Hour)}
		if s.budgetSpent(time.Now()) {
			t.Fatal("plan without max expired")
		}
		s.Reviewer = "Judge"
		start := time.Now().Add(-2 * time.Hour)
		s.Plan = &sprintPlan{Judge: "Judge", Tests: "unit", Max: "1h", Started: start, DeadlineMS: start.Add(time.Hour).UnixMilli()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	guard := filepath.Join(home, "stand-in")
	t.Setenv("CANDIDATE", bin)
	t.Setenv("SPRINT_DRIVE_BASHY_BIN", guard)
	if err := os.WriteFile(guard, []byte(`#!/bin/sh
if [ "$1 $2" = "sprint assign" ]; then touch "$HOME/dispatched"; exit 1; fi
exec "$CANDIDATE" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(bin, "sprint", "drive", "1", "--owner", "Ada", "--repo", root, "--no-push", "--test-runner", "sh -c", "--acceptance-cmd", "echo '--- FAIL: TestPlanted (0.01s)' && exit 1")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Stat(filepath.Join(home, "dispatched")); !os.IsNotExist(err) {
		t.Fatal("attempted assignment after hard stop")
	}
	q, err := loadWeaveQueue(dir)
	if err != nil || len(q.Stories) != 1 {
		t.Fatal(q, err)
	}
	s := q.Stories[0]
	if s.Column != "done" || len(s.Runs) != 0 || !strings.Contains(s.Plan.ReturnNote, "planned 1h, actual") || !strings.Contains(s.Plan.ReturnNote, ids[1]) {
		t.Fatalf("close: %+v", s)
	}
	recorded := false
	for _, entry := range s.Thread {
		if entry.Body == s.Plan.ReturnNote {
			recorded = true
		}
	}
	if !recorded {
		t.Fatal("missing planned versus actual thread entry")
	}
	rows, err := st.List()
	if err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	for _, it := range rows {
		switch it.ID {
		case ids[0]:
			if it.Status != "done" || it.Sprint != 1 {
				t.Fatal(it)
			}
		case ids[1]:
			if it.Status != "todo" || it.Sprint != 0 || it.SprintID != "" {
				t.Fatal(it)
			}
		default:
			if it.Sprint != 0 || it.Parent != "sprint:"+s.UUID || !strings.Contains(it.Title, "TestPlanted") {
				t.Fatal(it)
			}
		}
	}
	posts, err := bus.Posts()
	wakes := 0
	for _, p := range posts {
		if p.To == "Judge" && strings.Contains(p.Body, s.Plan.ReturnNote) {
			wakes++
		}
	}
	if err != nil || wakes != 1 {
		t.Fatalf("wakes %d: %v %+v", wakes, err, posts)
	}
}

// The decisions of the hard stop that need no built driver: when a budget is
// spent, and which names a failed gate yields for the todos it files.
func TestSprintBudgetSpentAndFailureNames(t *testing.T) {
	now := time.Now()
	past, future := now.Add(-time.Minute).UnixMilli(), now.Add(time.Minute).UnixMilli()
	for _, tc := range []struct {
		name string
		plan *sprintPlan
		want bool
	}{
		{"no supervision", nil, false},
		{"no hard stop", &sprintPlan{}, false},
		{"hard stop ahead", &sprintPlan{Max: "1h", DeadlineMS: future}, false},
		{"hard stop passed", &sprintPlan{Max: "1h", DeadlineMS: past}, true},
		{"deadline without a recorded stop", &sprintPlan{DeadlineMS: past}, false},
	} {
		if got := (&weaveStory{Plan: tc.plan}).budgetSpent(now); got != tc.want {
			t.Fatalf("%s: spent=%t, want %t", tc.name, got, tc.want)
		}
	}
	names := budgetFailures("--- FAIL: TestOne (0.01s)\n    --- FAIL: TestOne/case (0.00s)\n--- FAIL: TestOne (0.02s)\nsecret output\n")
	if len(names) != 2 || names[0] != "TestOne" || names[1] != "TestOne/case" {
		t.Fatalf("names: %q", names)
	}
	if got := budgetFailures("build failed: secret output"); len(got) != 1 || got[0] != "build or test gate" {
		t.Fatalf("no test name: %q", got)
	}
}
