package shape

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/issue"
	shapestate "github.com/qiangli/yoke/pkg/shape/state"
	"github.com/qiangli/yoke/pkg/src"
	"github.com/qiangli/yoke/pkg/todo"
)

func TestBashySourceTriageRoutesByAutonomy(t *testing.T) {
	previousRoute := issue.Route
	t.Cleanup(func() { issue.Route = previousRoute })
	var triageContext context.Context
	var firstCardID string
	issue.Route = func(ctx context.Context, filed issue.Filed, report issue.Issue) error {
		if !filed.Created && !filed.Reopened {
			return nil
		}
		triageContext = ctx
		id, err := ask.RaiseTriage(ctx, filed.ID, report.Text, report.Kind, "")
		firstCardID = id
		return err
	}

	for _, tc := range []struct {
		name, level         string
		retry, off, feature bool
	}{
		{name: "auto", level: LevelAuto},
		{name: "feature held", level: LevelAuto, feature: true},
		{name: "auto level with switch off", level: LevelAuto, off: true},
		{name: "approve", level: LevelApprove},
		{name: "observe", level: LevelObserve},
		{name: "unset"},
		{name: "retry after missing checkout", level: LevelAuto, retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			bashyHome := filepath.Join(home, ".bashy")
			t.Chdir(home)
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
			t.Setenv("BASHY_HOME", bashyHome)
			t.Setenv("BASHY_TODO_DIR", filepath.Join(bashyHome, "todo"))
			t.Setenv("BASHY_ROOM_DIR", filepath.Join(bashyHome, "room"))
			t.Setenv(ask.DirEnv, filepath.Join(bashyHome, "ask"))
			t.Setenv("BASHY_PRINCIPAL", "fake-owner")
			for _, key := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "BASHY_INSTANCE", "BASHY_SPRINT", "WEAVE_AGENT", "WEAVE_STORY"} {
				t.Setenv(key, "")
			}

			wantLevel := tc.level
			if tc.level == "" {
				wantLevel = LevelObserve
			} else if err := shapestate.WriteAutonomy(bashyHome, shapestate.AutonomyLevel{App: BashyKind, Level: tc.level, By: "fake-owner"}); err != nil {
				t.Fatal(err)
			}
			initCheckout := func() {
				checkout := filepath.Join(src.SrcDir(bashyHome), "github.com", "dhnt", "bashy")
				repo := forkFixtureRepo(t, checkout, false)
				commitForkFixture(t, repo, "initial", map[string]string{"README": "fixture"})
			}
			if tc.level == LevelAuto && !tc.off {
				if err := shapestate.SetAuto(bashyHome, true); err != nil {
					t.Fatal(err)
				}
			}
			if tc.level == LevelAuto && !tc.retry && !tc.off {
				initCheckout()
			}

			store, err := todo.UserStore("")
			if err != nil {
				t.Fatal(err)
			}
			report := issue.Issue{Kind: "runtime", Text: "Panic while opening Bashy", Labels: []string{issue.BashySourceLabel}, Snapshot: "first"}
			if tc.feature {
				report.Kind = issue.KindFeature
				wantLevel = LevelObserve
			}
			filed, err := issue.File(t.Context(), store, report)
			if tc.retry {
				if err == nil || filed.ID == "" {
					t.Fatalf("missing checkout should fail after saving the todo: filed=%+v err=%v", filed, err)
				}
				initCheckout()
			} else if err != nil {
				t.Fatal(err)
			}
			if _, err := issue.File(t.Context(), store, report); err != nil {
				t.Fatalf("route again: %v", err)
			}
			if cardID, err := ask.RaiseTriage(triageContext, filed.ID, report.Text, report.Kind, ""); err != nil || firstCardID != cardID {
				t.Fatalf("routing did not return the same result: first=%q retry=%q err=%v", firstCardID, cardID, err)
			}
			item, err := store.Resolve(filed.ID)
			if err != nil {
				t.Fatal(err)
			}
			cards, err := ask.ListApprovals()
			if err != nil {
				t.Fatal(err)
			}
			queues, err := filepath.Glob(filepath.Join(bashyHome, "weave", "*", "queue.json"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.off {
				proposals, err := shapestate.Proposals()
				if err != nil || len(proposals) != 1 || proposals[0].Action != "fix" || proposals[0].Subject != "todo:"+item.ID {
					t.Fatalf("proposals = %+v, err = %v", proposals, err)
				}
				if len(queues) != 0 || item.Weave != 0 || len(cards) != 0 {
					t.Fatalf("auto off: queues=%v cards=%d todo=%+v", queues, len(cards), item)
				}
				return
			}
			decisions, err := shapestate.ReadAutoLog(bashyHome)
			if err != nil {
				t.Fatal(err)
			}
			if tc.level == LevelAuto && len(decisions) > 0 && decisions[0].Event == "switch" {
				decisions = decisions[1:]
			}
			if len(decisions) != 1 || decisions[0].Ref != "todo:"+item.ID || decisions[0].Result != wantLevel {
				t.Fatalf("routing decisions = %+v", decisions)
			}
			if tc.feature && (!strings.Contains(decisions[0].Detail, "feature") || !strings.Contains(decisions[0].Detail, "supervise.kinds")) {
				t.Fatal(decisions)
			}
			switch wantLevel {
			case LevelAuto:
				if len(queues) != 1 || len(cards) != 0 || item.Weave == 0 || item.Priority != "p0" {
					t.Fatalf("queues=%v cards=%d todo=%+v", queues, len(cards), item)
				}
				checkSourceQueue(t, queues[0], item)
			case LevelApprove:
				if len(cards) != 1 || len(queues) != 0 || item.Weave != 0 {
					t.Fatalf("cards=%d queues=%v todo=%+v", len(cards), queues, item)
				}
				card := cards[0]
				n := card.Approval.Need
				var options []string
				for _, option := range card.Approval.Options {
					options = append(options, option.ID)
				}
				if card.ID != firstCardID || n.Kind != ask.NeedDecision || !n.CheckQuestion ||
					!reflect.DeepEqual(options, []string{"A", "B", "C"}) || n.Recommend != "A" || n.Default != "C" || !n.Deadline.After(card.Created) {
					t.Fatalf("decision card: need=%+v options=%v", n, options)
				}
			case LevelObserve:
				if len(cards) != 0 || len(queues) != 0 || item.Weave != 0 || firstCardID != "" {
					t.Fatalf("cards=%d queues=%v todo=%+v", len(cards), queues, item)
				}
			}
		})
	}
}

func checkSourceQueue(t *testing.T, path string, item *issue.Issue) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var queue struct {
		Items []struct {
			ID       int64
			Body     string
			Register string
		}
	}
	if err := json.Unmarshal(data, &queue); err != nil {
		t.Fatal(err)
	}
	if len(queue.Items) != 1 || queue.Items[0].ID != item.Weave || queue.Items[0].Register != item.ID {
		t.Fatalf("queue does not have exactly one linked run: %+v", queue)
	}
	for _, want := range []string{
		"bashy research " + item.ID + ", check bashy kb search and recorded decisions",
		"cite your sources in the todo",
		"Find the root cause before changing code",
		"Markdown \"Root cause\" heading",
		"land the cheapest reversible workaround first, record it in the todo's workaround field, and file the proper fix as a linked todo",
		"Pick the smallest sound fix that closes the item, leave refactors, new features and extra stories out of the change, and file anything else as a backlog todo",
	} {
		if !strings.Contains(queue.Items[0].Body, want) {
			t.Errorf("brief missing %q", want)
		}
	}
}
