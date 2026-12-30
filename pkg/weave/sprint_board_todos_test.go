package weave

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	todopkg "github.com/qiangli/yoke/pkg/todo"
)

func TestTodoBriefFirstSentenceAndTruncation(t *testing.T) {
	if got := todoBrief("First sentence here. Second one follows."); got != "First sentence here." {
		t.Fatalf("brief = %q", got)
	}
	if got := todoBrief("line one\nline   two"); got != "line one line two" {
		t.Fatalf("brief = %q", got)
	}
	long := strings.Repeat("x", 200)
	if got := todoBrief(long); len([]rune(got)) != 160 {
		t.Fatalf("brief len = %d, want 160", len([]rune(got)))
	}
	if got := todoBrief("  "); got != "" {
		t.Fatalf("brief = %q, want empty", got)
	}
}

func TestSprintBoardJSONListsSprintTodos(t *testing.T) {
	board, root := defaultFixture(t)
	seedSprints(t, board)
	// Retitle the seeded cards' store roots at the temp repo and add stories.
	q, err := loadWeaveQueue(board)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range q.Stories {
		s.StoryRoots = []string{root}
	}
	if err := saveWeaveQueue(board, q); err != nil {
		t.Fatal(err)
	}
	st := todopkg.RepoStore(root)
	add := func(sprint int64, title, body, prio, status string) {
		t.Helper()
		it, err := todopkg.Add(st, title, body, prio, nil, "", "")
		if err != nil {
			t.Fatal(err)
		}
		it.Sprint = sprint
		it.Status = status
		it.Assignee = "artist"
		if _, err := st.Save(it); err != nil {
			t.Fatal(err)
		}
	}
	add(7, "newest story", "Ship the thing. Then celebrate at length.", "p1", todopkg.StatusTodo)
	add(7, "other story", "Another body", "p2", todopkg.StatusDoing)
	add(30, "old story", "Old body.", "p0", todopkg.StatusTodo)
	add(999, "not a sprint story", "Nope.", "p0", todopkg.StatusTodo)

	if out, code := runSprint(t, "show", "7"); code != 0 || !strings.Contains(out, "newest story — assignee artist") {
		t.Error(out)
	}
	cmd := newWeaveBoardCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("board: %v\n%s", err, out.String())
	}
	var env struct {
		Result struct {
			Stories []struct {
				ID    int64           `json:"id"`
				Todos []boardTodoJSON `json:"todos"`
			} `json:"stories"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("decode board json: %v\n%s", err, out.String())
	}
	byID := map[int64][]boardTodoJSON{}
	for _, s := range env.Result.Stories {
		byID[s.ID] = s.Todos
	}
	got7 := byID[7]
	if len(got7) != 2 || got7[0].Title != "newest story" || got7[0].Brief != "Ship the thing." || got7[0].State != todopkg.StatusTodo || got7[0].Priority != "p1" || got7[0].ID == "" || got7[1].Title != "other story" {
		t.Fatalf("sprint 7 todos = %+v", got7)
	}
	if len(byID[30]) != 1 || byID[30][0].Title != "old story" {
		t.Fatalf("sprint 30 todos = %+v", byID[30])
	}
	if got12 := byID[12]; got12 == nil || len(got12) != 0 {
		t.Fatalf("sprint 12 todos = %+v, want empty non-nil list", got12)
	}
}

func TestLoadBoardTodosOmitsDoneUnlessAll(t *testing.T) {
	root := t.TempDir()
	doneSprint := &weaveStory{ID: 4242, Column: "done", StoryRoots: []string{root}}
	sprintTestStory(t, root, doneSprint.ID, "finished", "p1", todopkg.StatusDone)
	got, err := loadBoardTodos([]*weaveStory{doneSprint}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != nil {
		t.Fatalf("done sprint todos = %+v, want omitted (nil)", got[0])
	}
	got, err = loadBoardTodos([]*weaveStory{doneSprint}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0]) != 1 || got[0][0].Title != "finished" {
		t.Fatalf("done sprint todos with all = %+v", got[0])
	}
}

func TestSprintBoardBrief(t *testing.T) {
	board, root := defaultFixture(t)
	sprint := &weaveStory{
		ID: 1, Title: "current work", Epic: "release", Column: "review", Owner: "conductor",
		PrimaryGoal: "ship", StoryRoots: []string{root}, SpecRef: "spec", Acceptance: "tests pass",
		Continuity: "resume", Thread: []weaveComment{{Body: strings.Repeat("history ", 1<<17)}},
	}
	done := &weaveStory{ID: 2, Title: "past work", Column: "done", StoryRoots: []string{root}}
	backlog := &weaveStory{ID: 3, Title: "future work", Column: "backlog"}
	if err := saveWeaveQueue(board, &weaveQueue{Stories: []*weaveStory{sprint, done, backlog}}); err != nil {
		t.Fatal(err)
	}
	store := todopkg.RepoStore(root)
	story, err := todopkg.Add(store, "in flight", "First sentence. More detail.", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	story.Sprint = sprint.ID
	story.Status = todopkg.StatusDoing
	if _, err := store.Save(story); err != nil {
		t.Fatal(err)
	}
	sprintTestStory(t, root, done.ID, "finished", "p1", todopkg.StatusDone)

	rows := func(args ...string) []map[string]json.RawMessage {
		t.Helper()
		out, err := runBoardCommand(args...)
		if err != nil {
			t.Fatalf("board: %v\n%s", err, out)
		}
		if len(out) > 4096 {
			t.Fatalf("brief output = %d bytes, want at most 4 KiB", len(out))
		}
		var env struct {
			Result map[string]json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal([]byte(out), &env); err != nil {
			t.Fatal(err)
		}
		var stories []map[string]json.RawMessage
		if err := json.Unmarshal(env.Result["stories"], &stories); err != nil || len(env.Result) != 1 {
			t.Fatalf("unexpected result: %s (%v)", out, err)
		}
		return stories
	}
	got := rows("--json", "--brief", "--column", "doing, done")
	if len(got) != 2 || string(got[0]["column"]) != `"doing"` || string(got[1]["column"]) != `"done"` {
		t.Fatalf("unexpected columns: %v", got)
	}
	for _, row := range got {
		keys := []string{"id", "uuid", "title", "epic", "column", "owner", "primary_goal", "todos"}
		if len(row) != len(keys) {
			t.Fatalf("unexpected brief keys: %v", row)
		}
		for _, key := range keys {
			if row[key] == nil {
				t.Errorf("missing brief key %q", key)
			}
		}
	}
	full, err := loadWeaveQueue(board)
	if err != nil {
		t.Fatal(err)
	}
	if string(got[0]["uuid"]) != `"`+full.Stories[0].UUID+`"` || !bytes.Contains(got[0]["todos"], []byte(`"in flight"`)) || string(got[1]["todos"]) != "null" {
		t.Fatalf("unexpected UUID or todos: %v", got)
	}
	var todos []map[string]json.RawMessage
	if err := json.Unmarshal(got[0]["todos"], &todos); err != nil || len(todos) != 1 || len(todos[0]) != 6 {
		t.Fatalf("unexpected todo fields: %s (%v)", got[0]["todos"], err)
	}
	for _, key := range []string{"id", "seq", "title", "state", "priority", "brief"} {
		if todos[0][key] == nil {
			t.Errorf("missing todo key %q", key)
		}
	}
	got = rows("--json", "--brief", "--column", "done", "--all")
	if len(got) != 1 || !bytes.Contains(got[0]["todos"], []byte(`"finished"`)) {
		t.Fatalf("--all did not include the done sprint's story: %v", got)
	}
}

func TestSprintBoardColumn(t *testing.T) {
	board, _ := defaultFixture(t)
	seedSprints(t, board)
	got, err := runBoardCommand("--column", "backlog")
	if err != nil || !strings.Contains(got, "newest low") || strings.Contains(got, "doing:") || strings.Contains(got, "done:") {
		t.Fatalf("filtered text = %q, err = %v", got, err)
	}
	got, err = runBoardCommand("--json", "--column", "backlog,unknown")
	if err == nil || !strings.Contains(got, "unknown column") || !strings.Contains(got, "backlog,doing,done") {
		t.Fatalf("invalid column output = %q, err = %v", got, err)
	}
}

func runBoardCommand(args ...string) (string, error) {
	cmd := newWeaveBoardCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}
