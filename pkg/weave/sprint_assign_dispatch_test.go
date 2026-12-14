package weave

import (
	"bytes"
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/dispatch"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/issue"
	"github.com/qiangli/yoke/pkg/ladder"
	todopkg "github.com/qiangli/yoke/pkg/todo"
	"github.com/spf13/cobra"
)

func TestSprintAssignScored(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	pinFleetWith(t)
	var pool []ladder.Entrant
	for i, name := range []string{"worker", "high"} {
		pool = append(pool, ladder.Entrant{Agent: name, Free: true, Band: i + 3, Standings: map[ladder.Duty]ladder.DutyStanding{ladder.DutyCode: {R: 1850, RD: 50}}})
	}
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	var assignment sprintAssignEvent
	deps := sprintAssignDeps{seed: func() (int64, error) { return 5, nil }, launch: func(_ *cobra.Command, r sprintAssignLaunch) error {
		if assignment.Agent != r.Agent {
			t.Fatal("missing attribution")
		}
		return nil
	}, record: func(kind string, e sprintAssignEvent) error {
		if kind == "assign" {
			assignment = e
		}
		return nil
	}}
	for _, tc := range []struct{ manual, want, reason string }{{"", "worker", "surplus"}, {"high", "high", "manual override"}} {
		if err := sprintAssignDispatch(cmd, ladder.StoryTask{ID: "task", Band: 3, Duty: ladder.DutyCode, Rating: 1500}, pool, ladder.Lines{}, tc.manual, false, "repo", deps); err != nil {
			t.Fatal(err)
		}
		if assignment.Agent != tc.want || !strings.Contains(assignment.Reason, tc.reason) {
			t.Errorf("got %+v, want %v", assignment, tc)
		}
	}
	err := sprintAssignDispatch(cmd, ladder.StoryTask{ID: "task", Band: 5, Duty: ladder.DutyCode}, pool, ladder.Lines{}, "", false, "repo", deps)
	if err == nil || !strings.Contains(err.Error(), "L5") || !strings.Contains(err.Error(), "bashy resources utilization") {
		t.Errorf("need cause and next command, got %v", err)
	}
}

func TestHealScoredStart(t *testing.T) {
	root := setupIsolationFixture(t)
	t.Chdir(root)
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_SPRINT_DISPATCH_EXCLUDE", "")
	cat := pinFleetWith(t)
	for _, name := range []string{"agent-a", "agent-b"} {
		for _, err := range []error{
			cat.SaveTool(fleet.Tool{Name: "tool-" + name, Kind: fleet.ToolKindCLI, CLI: fleet.ToolCLI{Binary: "sh", Launch: fleet.ToolLaunch{Exec: "sh --model {model} {prompt}"}}}),
			cat.SaveModel(fleet.Model{Name: "model-" + name, Provider: "fixture", Band: 3, Plan: name}),
			cat.SaveAgent(fleet.Agent{Name: name, Tool: "tool-" + name, Model: "model-" + name}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	old := sprintAssignmentQuota
	t.Cleanup(func() { sprintAssignmentQuota = old })
	sprintAssignmentQuota = func(_ context.Context, now time.Time) dispatch.Accounts {
		soon, later := now.Add(time.Hour), now.Add(5*time.Hour)
		surplus := 40.
		return dispatch.Accounts{"agent-a": {Lane: "subscription", ResetAt: &later, Surplus: &surplus}, "agent-b": {Lane: "subscription", ResetAt: &soon, Surplus: &surplus}}
	}
	store := todopkg.RepoStore(root)
	item, err := todopkg.Add(store, "heal fixture", "repair", "p0", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	item.Labels = []string{issue.BashySourceLabel}
	id, err := QueueFromTodo(root, store, item, "fix")
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := weaveQueueDir(root)
	q, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	run := findWeaveItem(q, id)
	if run == nil || !run.SourceRepair {
		t.Fatal("lost repair marker")
	}
	pick, err := repairPick(context.Background(), root, run)
	if err != nil || pick.Agent != "agent-b" || !strings.Contains(pick.Reason, "surplus") {
		t.Fatalf("pick=%+v, err=%v", pick, err)
	}

	// The command must take the same pick through the real readiness
	// preflight. No smoke evidence was seeded, so nothing can launch.
	cmd := newWeaveStartCmd()
	cmd.SetArgs([]string{"--run", strconv.FormatInt(id, 10)})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "agent-b") || !strings.Contains(err.Error(), "--probe") {
		t.Fatalf("repair preflight = %v", err)
	}
}
