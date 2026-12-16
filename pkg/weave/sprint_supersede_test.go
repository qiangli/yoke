package weave

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/issue"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// S914 W4 (f7701e52d965): supersede is one recorded action with stated
// conditions.

func supersedeRig(t *testing.T, caller string, sprints ...*weaveStory) (dir, repo string) {
	t.Helper()
	dir, repo = t.TempDir(), t.TempDir()
	home := t.TempDir()
	t.Setenv("BASHY_SPRINT_DIR", dir)
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("BASHY_PRINCIPAL", "")
	t.Setenv("WEAVE_CONDUCTOR", caller)
	t.Chdir(repo)
	// A story is superseded inside its repository, as it is in use.
	if out, err := exec.Command(gitBin(), "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	prev := supersedeSteward
	supersedeSteward = func() string { return "host-steward" }
	t.Cleanup(func() { supersedeSteward = prev })
	for _, s := range sprints {
		s.StoryRoots = []string{repo}
	}
	if err := saveWeaveQueue(dir, &weaveQueue{Stories: sprints}); err != nil {
		t.Fatal(err)
	}
	return dir, repo
}

func saveStory(t *testing.T, repo string, it *issue.Issue) {
	t.Helper()
	if it.Created.IsZero() {
		it.Created = time.Now()
	}
	if it.Kind == "" {
		it.Kind = "story"
	}
	if _, err := todopkg.RepoStore(repo).Save(it); err != nil {
		t.Fatal(err)
	}
}

func loadStory(t *testing.T, repo, id string) *issue.Issue {
	t.Helper()
	it, err := todopkg.ResolveRef(todopkg.RepoStore(repo), id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func TestSupersedeRefusesWorkInProgress(t *testing.T) {
	_, repo := supersedeRig(t, "host-steward", &weaveStory{ID: 1, UUID: "u1", Column: "doing"}, &weaveStory{ID: 2, UUID: "u2", Column: "backlog"})
	saveStory(t, repo, &issue.Issue{ID: "aaaaaaaa0001", Title: "a", Status: todopkg.StatusDoing, Sprint: 1, SprintID: "u1"})
	out, code := runSprint(t, "supersede", "1", "--by", "2", "--trigger", "overlap")
	if code == 0 || !strings.Contains(out, "work in progress") || !strings.Contains(out, "bashy sprint yield") {
		t.Fatalf("exit=%d out=%s", code, out)
	}
	if out, code := runSprint(t, "supersede", "1", "--by", "9", "--trigger", "overlap"); code == 0 || !strings.Contains(out, "does not exist") {
		t.Fatalf("superseded by nothing: exit=%d out=%s", code, out)
	}
}

func TestSupersedeRecordsBothWaysAndPlacesOpenStories(t *testing.T) {
	prepared := time.Now()
	dir, repo := supersedeRig(t, "host-steward",
		&weaveStory{ID: 1, UUID: "u1", Title: "old", Column: "doing"},
		&weaveStory{ID: 2, UUID: "u2", Title: "new", Column: "backlog"},
		&weaveStory{ID: 3, UUID: "u3", Title: "older", Column: "backlog"},
	)
	saveStory(t, repo, &issue.Issue{ID: "aaaaaaaa0001", Title: "a", Status: todopkg.StatusReady, Sprint: 1, SprintID: "u1", PreparedBy: "p", Prepared: &prepared, PreparedDigest: "sha256:x"})
	saveStory(t, repo, &issue.Issue{ID: "bbbbbbbb0002", Title: "b", Status: todopkg.StatusTodo, Sprint: 1, SprintID: "u1"})
	saveStory(t, repo, &issue.Issue{ID: "cccccccc0003", Title: "c", Status: todopkg.StatusDone, Sprint: 1, SprintID: "u1"})
	saveStory(t, repo, &issue.Issue{ID: "dddddddd0004", Title: "d", Status: todopkg.StatusTodo, Sprint: 3, SprintID: "u3"})

	if out, code := runSprint(t, "supersede", "1", "--by", "2", "--trigger", "goals", "--open", "close"); code == 0 || !strings.Contains(out, "--reason") {
		t.Fatalf("open stories closed silently: exit=%d out=%s", code, out)
	}
	if out, code := runSprint(t, "supersede", "1", "--by", "2", "--trigger", "goals", "--open", "carry"); code != 0 {
		t.Fatalf("supersede: exit=%d out=%s", code, out)
	}
	for _, id := range []string{"aaaaaaaa0001", "bbbbbbbb0002"} {
		if it := loadStory(t, repo, id); it.Sprint != 2 || it.SprintID != "u2" || it.Status != todopkg.StatusTodo || it.PreparedBy != "" || it.Prepared != nil {
			t.Fatalf("carried story %s = %+v; want sprint 2, todo, to be prepared again", id, it)
		}
	}
	if it := loadStory(t, repo, "cccccccc0003"); it.Sprint != 1 || it.Status != todopkg.StatusDone {
		t.Fatalf("a closed story moved: %+v", it)
	}
	// Default destination: the backlog.
	if out, code := runSprint(t, "supersede", "3", "--by", "2", "--trigger", "overlap"); code != 0 {
		t.Fatalf("supersede: exit=%d out=%s", code, out)
	}
	if it := loadStory(t, repo, "dddddddd0004"); it.Sprint != 0 || it.SprintID != "" || it.Status != todopkg.StatusTodo {
		t.Fatalf("unsprinted story = %+v", it)
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, repl := findWeaveStory(q, 1), findWeaveStory(q, 2)
	if old.Column != "done" || old.SupersededBy != "#2" || strings.Join(repl.Supersedes, ",") != "#1,#3" {
		t.Fatalf("old=%s/%s new supersedes=%v", old.Column, old.SupersededBy, repl.Supersedes)
	}
	last := old.Thread[len(old.Thread)-1].Body
	if !strings.Contains(last, "superseded by #2 (trigger goals) by host-steward") || !strings.Contains(last, "[aaaaaaaa bbbbbbbb]") {
		t.Fatalf("old card = %q", last)
	}
	// A superseded sprint is counted apart from delivered work.
	m, err := boardMarks(q, time.Now().Add(-time.Hour), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if m.Superseded != 2 || m.Delivered != 0 {
		t.Fatalf("marks = %+v; want 2 superseded, 0 delivered", m)
	}
}

func TestSupersedeRefusesAnAgentNotHoldingIt(t *testing.T) {
	_, repo := supersedeRig(t, "some-worker",
		&weaveStory{ID: 1, UUID: "u1", Column: "doing", Lease: &weaveStoryLease{Holder: "mgr", At: time.Now().Add(-48 * time.Hour)}},
		&weaveStory{ID: 2, UUID: "u2", Column: "backlog"})
	saveStory(t, repo, &issue.Issue{ID: "aaaaaaaa0001", Title: "a", Status: todopkg.StatusTodo, Sprint: 1, SprintID: "u1"})
	saveStory(t, repo, &issue.Issue{ID: "eeeeeeee0005", Title: "landed", Kind: "feature", Status: todopkg.StatusDone})
	if out, code := runSprint(t, "supersede", "1", "--by", "2", "--trigger", "overlap"); code == 0 || !strings.Contains(out, "may not supersede") {
		t.Fatalf("sprint: exit=%d out=%s", code, out)
	}
	if out, code := runSprint(t, "supersede", "aaaaaaaa0001", "--by", "eeeeeeee0005", "--trigger", "landed"); code == 0 || !strings.Contains(out, "may not supersede") {
		t.Fatalf("story: exit=%d out=%s", code, out)
	}
	// The sprint's manager supersedes its own story; both bodies say so.
	t.Setenv("WEAVE_CONDUCTOR", "mgr")
	if out, code := runSprint(t, "supersede", "aaaaaaaa0001", "--by", "eeeeeeee0005", "--trigger", "landed"); code != 0 {
		t.Fatalf("manager: exit=%d out=%s", code, out)
	}
	old, repl := loadStory(t, repo, "aaaaaaaa0001"), loadStory(t, repo, "eeeeeeee0005")
	if old.Status != todopkg.StatusWontfix || !strings.Contains(old.Body, "Won't fix (mgr, ") || !strings.Contains(old.Body, "superseded by eeeeeeee (trigger landed)") || !strings.Contains(repl.Body, "Supersedes aaaaaaaa") {
		t.Fatalf("old=%+v repl body=%q", old, repl.Body)
	}
}
