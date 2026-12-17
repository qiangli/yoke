package feedback

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/todo"
)

func TestFeedbackTodosIncludesHostOnlyItemInsideRepo(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repo)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_TODO_DIR", filepath.Join(home, "todo"))
	t.Setenv("BASHY_FEEDBACK", "")
	// A host-only item exists only in the host store, not the repo store.
	host, err := todo.UserStoreAt(home, todo.DefaultOwner)
	if err != nil {
		t.Fatal(err)
	}
	it := issue.Issue{ID: "fb-hostonly1", Origin: "feedback:feedback", Title: "host only failure", Status: "todo", Kind: "bug", Created: time.Now().UTC()}
	if _, err := host.Save(&it); err != nil {
		t.Fatal(err)
	}
	items, err := feedbackTodos()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, got := range items {
		if got.ID == "fb-hostonly1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("feedbackTodos inside a repo missed the host-only item: %+v", items)
	}
}
