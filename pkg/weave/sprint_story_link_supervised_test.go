package weave

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/meet"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestNoStoryJoinsASupervisedRunningSprint(t *testing.T) {
	home, board, root := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", board)
	t.Setenv("BASHY_MEET_DIR", t.TempDir())
	if err := os.Mkdir(filepath.Join(root, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	seedSprints(t, board)
	q, err := loadWeaveQueue(board)
	if err != nil {
		t.Fatal(err)
	}
	findWeaveStory(q, 30).Column = "doing"
	findWeaveStory(q, 7).Plan = &sprintPlan{}
	if err := saveWeaveQueue(board, q); err != nil {
		t.Fatal(err)
	}
	for title, sprint := range map[string]int64{"unsupervised": 30, "backlog": 7, "unfinished": 7} {
		if _, err := defaultTodo(t, root, "add", title, "--sprint", strconv.FormatInt(sprint, 10)); err != nil {
			t.Fatal(err)
		}
		if !storyBelongsToSprint(storyByTitle(t, root, title), findWeaveStory(q, sprint)) {
			t.Fatalf("%s did not join sprint %d", title, sprint)
		}
	}
	q, err = loadWeaveQueue(board)
	if err != nil {
		t.Fatal(err)
	}
	s := findWeaveStory(q, 7)
	s.Column = "doing"
	if err := saveWeaveQueue(board, q); err != nil {
		t.Fatal(err)
	}
	refused := func(route string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "supervised sprint is running") ||
			!strings.Contains(err.Error(), "bashy todo add TITLE --no-sprint --parent STORY") ||
			!strings.Contains(err.Error(), "supervisor plans the next sprint") {
			t.Fatalf("%s refusal: %v", route, err)
		}
	}
	_, err = defaultTodo(t, root, "add", "extra", "--sprint", "7")
	refused("add", err)
	_, err = defaultTodo(t, root, "edit", storyByTitle(t, root, "unsupervised").ID, "--sprint", "7")
	refused("edit", err)
	if storyByTitle(t, root, "unsupervised").Sprint != 30 {
		t.Fatal("refused edit moved the story")
	}
	// A member linked to its own sprint again joins nothing.
	member := storyByTitle(t, root, "unfinished").ID
	if _, err := defaultTodo(t, root, "edit", member, "--sprint", "7"); err != nil {
		t.Fatalf("re-link of a member was refused: %v", err)
	}
	if storyByTitle(t, root, "unfinished").Sprint != 7 {
		t.Fatal("re-link moved the member")
	}

	store := todopkg.RepoStore(root)
	room, err := meet.Create(meet.CreateOptions{Topic: "Planning", Board: true, Human: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := meet.Mark(room.ID, "action", "write the guide"); err != nil {
		t.Fatal(err)
	}
	actions, err := meet.RoomActions(room.ID, store)
	if err != nil || len(actions) != 1 {
		t.Fatalf("actions: %v, %v", actions, err)
	}
	_, err = meet.AdoptActions(room.ID, meet.AdoptRequest{
		Store: store, Sprint: 7, Confirm: true, By: room.Human,
		Actions: []meet.ActionSpec{{Action: actions[0].ID, Accept: []string{"guide exists"}}},
	})
	refused("meet adopt", err)
	if items, err := store.List(); err != nil || len(items) != 3 {
		t.Fatalf("after refusals: %d stories, %v", len(items), err)
	}

	cmd := todopkg.NewTodoCmd()
	var stderr bytes.Buffer
	cmd.SetOut(io.Discard)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--base-dir", root, "add", "implicit"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if line := stderr.String(); strings.Count(line, "\n") != 1 || !strings.Contains(line, "supervised sprint #7 is running") {
		t.Fatalf("default add stderr: %q", line)
	}
	standalone := func(title string) {
		t.Helper()
		if it := storyByTitle(t, root, title); it.Sprint != 0 || it.SprintID != "" || it.SprintTitle != "" {
			t.Fatalf("%s still linked to sprint %d", title, it.Sprint)
		}
	}
	standalone("implicit")
	if _, err := defaultTodo(t, root, "edit", storyByTitle(t, root, "backlog").ID, "--sprint", "0"); err != nil {
		t.Fatal(err)
	}
	standalone("backlog")
	if _, err := returnBudgetStories(s, root, time.Now(), drainGateOutcome{Passed: true}); err != nil {
		t.Fatal(err)
	}
	standalone("unfinished")
}
