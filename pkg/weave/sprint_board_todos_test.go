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
		if _, err := st.Save(it); err != nil {
			t.Fatal(err)
		}
	}
	add(7, "newest story", "Ship the thing. Then celebrate at length.", "p1", todopkg.StatusTodo)
	add(7, "other story", "Another body", "p2", todopkg.StatusDoing)
	add(30, "old story", "Old body.", "p0", todopkg.StatusTodo)
	add(999, "not a sprint story", "Nope.", "p0", todopkg.StatusTodo)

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
