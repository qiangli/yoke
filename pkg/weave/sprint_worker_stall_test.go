package weave

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/ladder"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

func TestSprintWorkerStallLadder(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	board := filepath.Join(home, "sprint")
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", board)
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_STALL_FRESH", "10s")
	t.Setenv("BASHY_STALL_CLAIMED", "30s")
	t.Setenv("WEAVE_CONDUCTOR", "manager")
	cat := pinFleetWith(t)
	for _, e := range []error{cat.SaveTool(fleet.Tool{Name: "tool-a"}), cat.SaveModel(fleet.Model{Name: "model-a", Band: 3}), cat.SaveAgent(fleet.Agent{Name: "agent-a", Tool: "tool-a", Model: "model-a", Band: 3})} {
		if e != nil {
			t.Fatal(e)
		}
	}
	st := todopkg.RepoStore(repo)
	story, err := todopkg.Add(st, "implement", "body", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story.Sprint, story.Weave, story.Assignee = 1, 1, "agent-a"
	if _, err := st.Save(story); err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	dir, err := weaveQueueDir(repo)
	if err != nil {
		t.Fatal(err)
	}
	run := &weaveItem{ID: 1, Created: start, StartedAt: start, State: "working", Register: story.ID, Owner: "agent-a", Points: 1, Band: 3, LaunchSpec: &weaveLaunchSpec{Agent: "agent-a"}}
	if err := saveWeaveQueue(dir, &weaveQueue{Root: repo, Items: []*weaveItem{run}, NextID: 2}); err != nil {
		t.Fatal(err)
	}
	card := &weaveStory{ID: 1, Column: "doing", Runs: []sprintRun{{Repo: filepath.Base(repo), Queue: filepath.Base(dir), ID: 1, Born: start}}, StoryRoots: []string{repo}}
	if err := saveWeaveQueue(board, &weaveQueue{Stories: []*weaveStory{card}}); err != nil {
		t.Fatal(err)
	}
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(logs, "issue-1.log")
	output := func(after time.Duration, line string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(line + "\n"); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		at := start.Add(after)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	cmd := &cobra.Command{}
	check := func(sec int, want string) *weaveStory {
		t.Helper()
		if err := CheckSprintWorkerStalls(cmd, 1, start.Add(time.Duration(sec)*time.Second), 0, 0); err != nil {
			t.Fatal(err)
		}
		q, err := loadWeaveQueue(board)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, entry := range q.Stories[0].Thread {
			kinds = append(kinds, entry.Kind)
		}
		if got := strings.Join(kinds, ","); got != want {
			t.Fatalf("at %ds got %q, want %q", sec, got, want)
		}
		return q.Stories[0]
	}
	output(0, "[weave] launch started at=test")
	check(9, "")
	check(10, "nudge")
	// Worker resumes. Growth must reset the durable rung even after a nudge.
	for _, sec := range []int{11, 35, 59} {
		output(time.Duration(sec)*time.Second, "working")
		c := check(sec+20, "nudge")
		if c.Runs[0].Progress.Rung != "" {
			t.Fatal("progress did not reset ladder")
		}
	}
	output(80*time.Second, "waiting for approval")
	check(109, "nudge")
	check(110, "nudge,nudge")
	c := check(111, "nudge,nudge,step-in")
	if !strings.Contains(c.Thread[2].Body, "approval") {
		t.Fatal(c.Thread[2])
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Items[0].Comments) != 2 || q.Items[0].Comments[0].Kind != "steering" {
		t.Fatalf("worker steering: %+v", q.Items[0].Comments)
	}
	oldPool, oldKill, oldLaunch := sprintReassignSeatPool, sprintReassignKillRun, sprintReassignLaunchRun
	defer func() {
		sprintReassignSeatPool, sprintReassignKillRun, sprintReassignLaunchRun = oldPool, oldKill, oldLaunch
	}()
	sprintReassignSeatPool = func(string, []ladder.Event, time.Time, ...sprintAssignExclusions) ([]ladder.Entrant, ladder.Lines, error) {
		return []ladder.Entrant{{Agent: "agent-b", Band: 3, Free: true}}, ladder.Lines{}, nil
	}
	sprintReassignKillRun = func(_ *cobra.Command, _ string, id int64) error {
		return withWeaveQueueLock(dir, func(q *weaveQueue) error { findWeaveItem(q, id).State = "killed"; return nil })
	}
	launches := 0
	sprintReassignLaunchRun = func(_ *cobra.Command, _ string, agent string, id int64, _ time.Duration) error {
		launches++
		if agent != "agent-b" || id != 2 {
			t.Fatalf("bad launch %s %d", agent, id)
		}
		return nil
	}
	c = check(112, "nudge,nudge,step-in,reassign")
	if launches != 1 || len(c.Runs) != 2 || len(sprintReassignChain(c, story.ID)) != 1 {
		t.Fatalf("invalid replacement: launches=%d links=%v", launches, c.Runs)
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		next := findWeaveItem(q, 2)
		next.StartedAt = start.Add(112 * time.Second)
		next.State = "working"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	check(122, "nudge,nudge,step-in,reassign,nudge")
	check(123, "nudge,nudge,step-in,reassign,nudge,step-in")
	c = check(124, "nudge,nudge,step-in,reassign,nudge,step-in,split-needed,reassign")
	if launches != 1 || len(c.Runs) != 2 || !strings.Contains(c.Thread[len(c.Thread)-1].Body, "Steward") {
		t.Fatal("attempt limit did not report to steward")
	}

}

func TestSprintWorkerStallWorkspaceChange(t *testing.T) {
	workspace := t.TempDir()
	p := filepath.Join(workspace, "nested")
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(p, "work")
	if err := os.WriteFile(file, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	run := &weaveItem{State: "working", Workspace: workspace}
	progress, _, err := workerObservation(t.TempDir(), run)
	if err != nil || !progress.Workspace.Equal(at) || !progress.Output.IsZero() {
		t.Fatalf("progress=%+v err=%v", progress, err)
	}
}
