package weave

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestSprintPlanNoHistory(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := mustStoryRoot(t)
	if out, code := runSprint(t, "add", "planning"); code != 0 {
		t.Fatal(out)
	}
	store := todopkg.RepoStore(root)
	it, err := todopkg.Add(store, "plan this", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	it.Sprint = 1
	if _, err = store.Save(it); err != nil {
		t.Fatal(err)
	}
	out, code := runSprint(t, "plan", "1", "--schedule", "--agents", "2")
	if code != 0 || !strings.Contains(strings.Split(out, "\n")[0], "no history") || !strings.Contains(out, it.ID) || strings.Contains(out, "makespan") {
		t.Fatalf("exit %d: %s", code, out)
	}
}

func TestSprintPlanMeasuredReplay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := mustStoryRoot(t)
	if out, code := runSprint(t, "add", "replay"); code != 0 {
		t.Fatal(out)
	}
	store := todopkg.RepoStore(root)
	var ids []string
	for _, title := range []string{"first", "second", "third"} {
		it, err := todopkg.Add(store, title, "", "p1", nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		it.Sprint = 1
		it.Points = 3
		it.Kind = "feature"
		it.Resources = []string{"gate"}
		if len(ids) == 2 {
			it.Depends = []string{ids[0]}
		}
		if _, err = store.Save(it); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, it.ID)
	}
	dir, err := sprintStoreDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		s := findWeaveStory(q, 1)
		start := time.Now().Add(-time.Hour)
		for i, id := range ids {
			s.Thread = append(s.Thread, weaveComment{Kind: "system", Author: "worker", At: start, Body: "worker claimed story " + id[:8] + " — fixture"},
				weaveComment{Kind: "decision", Author: "worker", At: start.Add(time.Duration(i+1) * time.Minute), Body: "worker submitted story " + id[:8] + " for merge/closure"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cap  string
		want time.Duration
	}{{"gate=1", 6 * time.Minute}, {"gate=2", 4 * time.Minute}} {
		out, code := runSprint(t, "plan", "1", "--schedule", "--agents", "2", "--capacity", tc.cap, "--replay", "--json")
		var got sprintSchedule
		if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got.Plan == nil || got.Risk == nil || got.Plan.Makespan != tc.want || got.Risk.Makespan != tc.want*3/2 || len(got.Stories) != 3 || got.Stories[0].Measurement.Runs != 3 {
			t.Fatalf("exit %d: %s", code, out)
		}
	}
}
