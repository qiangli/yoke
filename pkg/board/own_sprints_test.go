package board

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A page for a person leaves out bashy's own sprints and the stories of its
// source under $BASHY_HOME/src; every other reader gets the whole board.
func TestHideBashyLeavesOutItsSprintsAndStories(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_TODO_DIR", t.TempDir())
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/plinth")
	t.Chdir(t.TempDir())
	own := filepath.Join(home, "src", "github.com", "qiangli", "bashy")
	person := filepath.Join(home, "src", "local", "my-app")
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// With the setting on, the board makes a card from each record.
	write(filepath.Join(home, "console", "ui.json"), `{"bashy_sprints":"show"}`)
	for id, c := range map[string]struct{ title, root string }{
		"88888888-8888-5888-8888-888888888888": {"Inside bashy", own},
		"99999999-9999-5999-8999-999999999999": {"My app", person},
	} {
		if err := os.MkdirAll(filepath.Join(c.root, "docs", "todo"), 0o755); err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(c.root, "docs", "sprint", id+".md"),
			"---\nsprint_id: "+id+"\ntitle: "+c.title+"\ncolumn: backlog\n---\n")
	}
	for _, hide := range []bool{false, true} {
		b := &Board{Runs: []Run{{Repo: own}}}
		if err := (sprintSource{}).Load(context.Background(), b, Options{All: true, HideBashy: hide}); err != nil {
			t.Fatal(err)
		}
		var titles []string
		for _, s := range b.Sprints {
			titles = append(titles, s.Title)
		}
		if slices.Contains(titles, "Inside bashy") == hide || !slices.Contains(titles, "My app") || b.BashyHidden != hide {
			t.Errorf("HideBashy=%t: sprints %q, hidden=%t", hide, titles, b.BashyHidden)
		}
		stores, _ := todoStores(b, Options{HideBashy: hide})
		var roots []string
		for _, st := range stores {
			roots = append(roots, st.root)
		}
		if slices.Contains(roots, filepath.Join(own, "docs", "todo")) == hide || !slices.Contains(roots, filepath.Join(person, "docs", "todo")) {
			t.Errorf("HideBashy=%t: story stores %q", hide, roots)
		}
	}
}
