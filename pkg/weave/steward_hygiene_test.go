package weave

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/otelquery"
	"github.com/qiangli/yoke/pkg/shape/state"
	todopkg "github.com/qiangli/yoke/pkg/todo"
)

// S914 W3 (383af2c44881).

func hygieneBoard(t *testing.T, stories ...*weaveStory) (string, string) {
	t.Helper()
	dir, repo := t.TempDir(), t.TempDir()
	t.Setenv("BASHY_SPRINT_DIR", dir)
	t.Setenv("BASHY_HOME", t.TempDir())
	t.Chdir(repo)
	for _, s := range stories {
		s.StoryRoots = []string{repo}
	}
	if err := saveWeaveQueue(dir, &weaveQueue{Stories: stories}); err != nil {
		t.Fatal(err)
	}
	return dir, repo
}

func addStory(t *testing.T, repo, id string, sprint int64, status string) {
	t.Helper()
	if _, err := todopkg.RepoStore(repo).Save(&issue.Issue{ID: id, Title: id, Kind: "story", Status: status, Sprint: sprint, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
}

// wrappedUpRepo makes the story root what sprint end requires: a git
// repository with everything committed and pushed.
func wrappedUpRepo(t *testing.T, repo string) {
	t.Helper()
	origin := t.TempDir()
	for _, args := range [][]string{
		{"-C", origin, "init", "-q", "--bare"},
		{"-C", repo, "init", "-q"},
		{"-C", repo, "add", "-A"},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-qm", "stories"},
		{"-C", repo, "remote", "add", "origin", origin},
		{"-C", repo, "push", "-q", "-u", "origin", "HEAD"},
	} {
		if out, err := exec.Command(gitBin(), args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func balanced(time.Time, time.Time) (otelquery.Marks, error) {
	return otelquery.Marks{OpenInSprints: 5, OpenSprints: 2, Closed: 7, Opened: 7, Delivered: 6}, nil
}

func TestStewardClosesFinishedSprint(t *testing.T) {
	dir, repo := hygieneBoard(t,
		&weaveStory{ID: 5, Title: "finished, no manager", Column: "doing", PrimaryGoal: "ship it", SpecRef: "docs/spec.md"},
		&weaveStory{ID: 6, Title: "finished, managed", Column: "doing", Lease: &weaveStoryLease{Holder: "mgr", At: time.Now()}},
		&weaveStory{ID: 8, Title: "still open", Column: "doing"},
	)
	addStory(t, repo, "aaaaaaaa0005", 5, todopkg.StatusDone)
	addStory(t, repo, "bbbbbbbb0006", 6, todopkg.StatusDone)
	addStory(t, repo, "cccccccc0008", 8, todopkg.StatusReady)
	if err := state.SetAuto(os.Getenv("BASHY_HOME"), true); err != nil {
		t.Fatal(err)
	}
	wrappedUpRepo(t, repo)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEAVE_CONDUCTOR", "host-steward")
	seedLiveAgent(t, "host-steward")
	var tells []string
	opts := HygieneOptions{Steward: "host-steward", Marks: balanced, Window: 7 * 24 * time.Hour, MarkDays: 10,
		Tell:  func(to, body string) error { tells = append(tells, to+": "+body); return nil },
		Raise: func(string, []string) error { t.Fatal("balanced delivery raised an item"); return nil }}
	r, err := StewardHygiene(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StewardHygiene(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	col := map[int64]string{}
	for _, s := range q.Stories {
		col[s.ID] = s.Column
	}
	if col[5] != "done" || col[6] != "doing" || col[8] != "doing" || r.Ended != 1 {
		t.Fatalf("columns=%v report=%+v", col, r)
	}
	if len(tells) != 1 || !strings.HasPrefix(tells[0], "mgr: sprint #6") {
		t.Fatalf("the managed sprint's manager must be told exactly once: %q", tells)
	}
	if line := r.Line(); line != "open sprints 2, closed today 1, ready to close 1, raised: none" {
		t.Fatalf("hourly line = %q", line)
	}
}

func TestWaterMarkRaisesHoldAndOneItem(t *testing.T) {
	dir, repo := hygieneBoard(t,
		&weaveStory{ID: 11, Title: "stale", Column: "doing"},
		&weaveStory{ID: 12, Title: "small", Column: "doing", Thread: []weaveComment{{At: time.Now(), Kind: "decision", Body: "mgr accepted story dddddddd: ok"}}},
	)
	addStory(t, repo, "eeeeeeee0011", 11, todopkg.StatusReady)
	addStory(t, repo, "ffffffff0012", 12, todopkg.StatusDoing)
	over := func(time.Time, time.Time) (otelquery.Marks, error) {
		return otelquery.Marks{OpenInSprints: 30, OpenSprints: 2, Closed: 7, Opened: 3, Delivered: 1}, nil
	}
	opts := HygieneOptions{Marks: over, Window: 7 * 24 * time.Hour, MarkDays: 10, Tell: func(string, string) error { return nil }}
	var r HygieneReport
	for i := 0; i < 2; i++ {
		var err error
		if r, err = StewardHygiene(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}
	if !r.Mark || r.Trigger || !strings.Contains(r.Item, "30 open stories") || !strings.Contains(r.Item, "park sprints [#11]") ||
		!strings.Contains(r.Item, "merge sprints [#12]") || !strings.Contains(r.Item, "unsprint stories [eeeeeeee]") {
		t.Fatalf("report = %+v", r)
	}
	pending, err := ask.PendingNeeds()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range pending {
		if p.IsNeed() && strings.HasPrefix(p.Approval.Need.Title, "New sprint starts held") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("water-mark items upward = %d, want ONE", n)
	}
	q, _ := loadWeaveQueue(dir)
	for _, s := range q.Stories {
		if s.Column != "doing" {
			t.Fatalf("the steward moved sprint #%d", s.ID)
		}
	}
	if mark, trigger := WaterMark(otelquery.Marks{Opened: 4, Delivered: 0}, 10); mark || !trigger {
		t.Fatalf("growth with nothing delivered must raise the trigger: mark=%v trigger=%v", mark, trigger)
	}
}

func TestDeliveryMatchingGrowthRaisesNothing(t *testing.T) {
	hygieneBoard(t, &weaveStory{ID: 21, Column: "doing"})
	raised := 0
	r, err := StewardHygiene(context.Background(), HygieneOptions{Marks: balanced, Window: 7 * 24 * time.Hour, MarkDays: 10,
		Tell: func(string, string) error { return nil }, Raise: func(string, []string) error { raised++; return nil }})
	if err != nil || r.Mark || r.Trigger || raised != 0 || r.Item != "" {
		t.Fatalf("report=%+v raised=%d err=%v", r, raised, err)
	}
}

func TestStewardProposesEndingFinishedSprintWhileAutoOff(t *testing.T) {
	dir, repo := hygieneBoard(t, &weaveStory{ID: 5, Title: "finished", Column: "doing"})
	addStory(t, repo, "aaaaaaaa0005", 5, todopkg.StatusDone)
	r, err := StewardHygiene(t.Context(), HygieneOptions{
		Marks: balanced, Window: 7 * 24 * time.Hour, MarkDays: 10,
		End: func(context.Context, int64, string) error {
			t.Fatal("attempted to end the finished sprint")
			return nil
		},
	})
	if err != nil || r.ReadyToClose != 1 || r.Ended != 0 {
		t.Fatalf("report=%+v err=%v", r, err)
	}
	q, err := loadWeaveQueue(dir)
	if err != nil || q.Stories[0].Column != "doing" || q.Stories[0].Lease != nil {
		t.Fatalf("board=%+v err=%v", q, err)
	}
	proposals, err := state.Proposals()
	if err != nil || len(proposals) != 1 || proposals[0].Action != "end-sprint" || proposals[0].Subject != "sprint 5" {
		t.Fatalf("proposals=%+v err=%v", proposals, err)
	}
}
