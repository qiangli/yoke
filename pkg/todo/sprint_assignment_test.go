package todo

import (
	"bytes"
	"errors"
	"testing"

	"github.com/qiangli/yoke/pkg/issue"
)

func TestSprintAssignmentRefusalBeforeSave(t *testing.T) {
	saveSprintSeams(t)
	pinTodoAgents(t, "helper")
	st := RepoStore(t.TempDir())
	sf := func() (*issue.Store, string, error) { return st, "repo", nil }
	it, err := Add(st, "open task", "", "p1", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	it.Sprint = 1
	if _, err := st.Save(it); err != nil {
		t.Fatal(err)
	}
	old := CheckSprintAssignment
	t.Cleanup(func() { CheckSprintAssignment = old })
	refused := errors.New("delegate this task")
	var calls []string
	CheckSprintAssignment = func(n int64, id, target string) error {
		if n != 1 || target != "helper" {
			t.Fatal(n, target)
		}
		calls = append(calls, id)
		return refused
	}
	add, edit := newAddCmd(sf), newEditCmd(sf)
	add.SetArgs([]string{"new task", "--sprint", "1", "--owner", "helper"})
	edit.SetArgs([]string{it.ID, "--owner", "helper"})
	add.SetOut(&bytes.Buffer{})
	add.SetErr(&bytes.Buffer{})
	edit.SetOut(&bytes.Buffer{})
	edit.SetErr(&bytes.Buffer{})
	if err := add.Execute(); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if err := edit.Execute(); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] != "" || calls[1] != it.ID {
		t.Fatal(calls)
	}
	all, err := st.List()
	if err != nil || len(all) != 1 || all[0].Assignee != "" {
		t.Fatal(all, err)
	}
}
