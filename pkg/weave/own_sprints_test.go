package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	ownSprintID    = "88888888-8888-5888-8888-888888888888"
	personSprintID = "99999999-9999-5999-8999-999999999999"
)

// ownSprintHome is a home with bashy's source and one project of the person
// under src/, each with an open sprint record, and a working directory that is
// no checkout.
func ownSprintHome(t *testing.T) (home, own string) {
	t.Helper()
	home = t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("HOME", home)
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_PRINCIPAL", "dhnt:agent/plinth")
	own = filepath.Join(home, "src", "github.com", "qiangli", "bashy")
	person := filepath.Join(home, "src", "example.com", "team", "app")
	for _, root := range []string{own, person} {
		if err := os.MkdirAll(filepath.Join(root, "docs", "todo"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeRecordFile(t, own, sprintRecord{UUID: ownSprintID, Title: "Inside bashy", Seq: 21, Column: "backlog"})
	writeRecordFile(t, person, sprintRecord{UUID: personSprintID, Title: "Team sprint", Seq: 12, Column: "backlog"})
	t.Chdir(t.TempDir())
	return home, own
}

func showOwnSprints(t *testing.T, home string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "console"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "console", "ui.json"), []byte(`{"bashy_sprints":"show"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustSprint(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runSprintErr(t, args...)
	if err != nil {
		t.Fatal(err, out)
	}
	return out
}

// A fresh install has bashy's source under $BASHY_HOME/src. Its open sprints
// are not the person's.
func TestBoardLeavesBashysOwnRecordsAloneOutsideACheckout(t *testing.T) {
	home, _ := ownSprintHome(t)
	out := mustSprint(t, "board")
	if strings.Contains(out, "Inside bashy") || !strings.Contains(out, "Team sprint") {
		t.Fatalf("want only the person's sprint:\n%s", out)
	}
	showOwnSprints(t, home)
	if out := mustSprint(t, "board"); !strings.Contains(out, "Inside bashy") {
		t.Fatalf("the setting shows bashy's sprints:\n%s", out)
	}
}

// An earlier release already made the cards. The lists leave them out; the
// checkout itself and the machine-readable board still have them.
func TestListsHideBashysOwnCardsOutsideACheckout(t *testing.T) {
	home, own := ownSprintHome(t)
	elsewhere, _ := os.Getwd()
	gitInitCommit(t, own, "README.md", "x")
	t.Chdir(own)
	for _, verb := range []string{"board", "status", "agenda"} {
		if out := mustSprint(t, verb); !strings.Contains(out, "Inside bashy") {
			t.Fatalf("inside the checkout, sprint %s is unchanged:\n%s", verb, out)
		}
	}
	t.Chdir(elsewhere)
	mustSprint(t, "board") // makes the person's card

	lists := func() map[string]string {
		today, err := TodaySprints()
		if err != nil {
			t.Fatal(err)
		}
		todayRaw, _ := json.Marshal(today)
		record, err := AgendaJSON(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return map[string]string{
			"board": mustSprint(t, "board"), "status": mustSprint(t, "status"), "status --json": mustSprint(t, "status", "--json"),
			"agenda": mustSprint(t, "agenda"), "Today": string(todayRaw), "planning page": string(record),
		}
	}
	// A developer's clone, wherever it is.
	clone := t.TempDir()
	gitInitCommit(t, clone, "README.md", "x")
	if out, err := sprintGit(clone, "remote", "add", "origin", "git@github.com:qiangli/bashy.git"); err != nil {
		t.Fatal(out, err)
	}
	t.Chdir(clone)
	if out := mustSprint(t, "board"); !strings.Contains(out, "Inside bashy") {
		t.Errorf("inside a clone of bashy, the board is unchanged:\n%s", out)
	}
	// The person's own project.
	project := t.TempDir()
	gitInitCommit(t, project, "README.md", "x")
	t.Chdir(project)
	if out := mustSprint(t, "board"); strings.Contains(out, "Inside bashy") {
		t.Errorf("inside the person's project, bashy's sprint shows:\n%s", out)
	}
	t.Chdir(elsewhere)
	for name, out := range lists() {
		if strings.Contains(out, "Inside bashy") || !strings.Contains(out, "Team sprint") {
			t.Errorf("%s: want only the person's sprint:\n%s", name, out)
		}
	}
	if out := mustSprint(t, "board", "--json"); !strings.Contains(out, "Inside bashy") {
		t.Errorf("board --json is complete:\n%s", out)
	}
	showOwnSprints(t, home)
	for name, out := range lists() {
		if !strings.Contains(out, "Inside bashy") {
			t.Errorf("%s: the setting shows bashy's sprints:\n%s", name, out)
		}
	}
}

// Work that runs on this computer stays in status, whoever's sprint it is.
func TestStatusKeepsARunningBashySprint(t *testing.T) {
	_, own := ownSprintHome(t)
	start := time.Now().UTC().Add(-time.Minute)
	dir, err := sprintStoreDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := withWeaveQueueLock(dir, func(q *weaveQueue) error {
		q.Stories = append(q.Stories, &weaveStory{ID: 21, UUID: ownSprintID, Title: "Inside bashy", Column: "doing",
			StoryRoots: []string{own}, Boxes: []weaveStoryBox{{StartedAt: start, Cutoff: start.Add(time.Hour)}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if out := mustSprint(t, "status"); !strings.Contains(out, "Inside bashy") {
		t.Fatalf("a running sprint must not vanish from status:\n%s", out)
	}
}
