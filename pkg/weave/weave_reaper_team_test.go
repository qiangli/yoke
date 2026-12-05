package weave

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/ask"
	"github.com/qiangli/yoke/pkg/role"
	"github.com/qiangli/yoke/pkg/team"
)

func TestReaperFlaggedRunYieldsOnePendingRequestAtConductor(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv(ask.DirEnv, filepath.Join(home, "ask"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	for _, k := range []string{"BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_SPRINT", "WEAVE_STORY"} {
		t.Setenv(k, "")
	}
	// Sprint board holding sprint 791, so the run resolves to it.
	sprintDir := filepath.Join(home, "sprint")
	if err := os.MkdirAll(sprintDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveQueue(sprintDir, &weaveQueue{Stories: []*weaveStory{{ID: 791}}}); err != nil {
		t.Fatal(err)
	}
	oldSeats := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{{Number: 791, Holder: "conductor-fixture", Liveness: role.LivenessLive}}, nil
	}
	t.Cleanup(func() { role.SprintSeats = oldSeats })

	now := time.Now().UTC()
	q := &weaveQueue{Root: "/tmp/repo", Items: []*weaveItem{{
		ID: 2, Title: "flagged work", State: "submitted", ArenaSprint: 791,
		Created: now.Add(-2 * time.Hour), FinishedAt: now.Add(-2 * time.Hour),
	}}}
	for i := 0; i < 3; i++ {
		weaveReapPass(q, "", "", now)
	}
	if !q.Items[0].NeedsSteward {
		t.Fatal("run was not flagged needs-steward")
	}
	pending, err := ask.PendingNeeds()
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 {
		t.Fatalf("pending needs = %d, want exactly 1 after three sweeps", len(pending))
	}
	n := pending[0].Approval.Need
	if n == nil || n.Kind != ask.NeedAction || n.RequestRoute == nil {
		t.Fatalf("unexpected need: %+v", n)
	}
	if n.RequestRoute.CurrentLink != "conductor:791" || n.RequestRoute.Holder != "conductor-fixture" {
		t.Fatalf("request at %q held by %q, want conductor:791/conductor-fixture", n.RequestRoute.CurrentLink, n.RequestRoute.Holder)
	}
	if n.Key != "weave-run:repo:2:needs-steward" {
		t.Fatalf("idempotency key = %q", n.Key)
	}
	if len(n.Refs) != 1 || n.Refs[0] != "run:2" || !strings.Contains(n.Title, "Run 2") {
		t.Fatalf("refs/title: %v %q", n.Refs, n.Title)
	}
}

func writeRolesJSON(t *testing.T, path string, roles map[string]team.Role) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"roles": roles})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readRolesJSON(t *testing.T, path string) map[string]team.Role {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Roles map[string]team.Role `json:"roles"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Roles
}

func TestReclaimSprintEndRemovesSprintRolesKeepsHost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_COORD_DIR", filepath.Join(home, "coord"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	writeRolesJSON(t, filepath.Join(home, "team", "roles.json"), map[string]team.Role{
		"architect:791": {Label: "architect:791", ReportsTo: "steward", Scope: "sprint:791"},
		"host-role":     {Label: "host-role", ReportsTo: "steward", Scope: "host"},
	})
	if _, err := reclaimStoryResources(storyReclaimOptions{SprintID: 791, ClosingVerb: "sprint end"}); err != nil {
		t.Fatal(err)
	}
	roles := readRolesJSON(t, filepath.Join(home, "team", "roles.json"))
	if _, ok := roles["architect:791"]; ok {
		t.Fatal("sprint-scoped role survived sprint end")
	}
	if _, ok := roles["host-role"]; !ok {
		t.Fatal("host role was removed on sprint end")
	}
}

func TestReclaimTodoCloseRemovesTaskRoles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_COORD_DIR", filepath.Join(home, "coord"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	writeRolesJSON(t, filepath.Join(home, "team", "roles.json"), map[string]team.Role{
		"task-role": {Label: "task-role", ReportsTo: "steward", Scope: "task:abc12345"},
		"host-role": {Label: "host-role", ReportsTo: "steward", Scope: "host"},
	})
	if _, err := reclaimStoryResources(storyReclaimOptions{StoryID: "abc12345", ClosingVerb: "todo done"}); err != nil {
		t.Fatal(err)
	}
	roles := readRolesJSON(t, filepath.Join(home, "team", "roles.json"))
	if _, ok := roles["task-role"]; ok {
		t.Fatal("task-scoped role survived todo close")
	}
	if _, ok := roles["host-role"]; !ok {
		t.Fatal("host role was removed on todo close")
	}
}

// The request belongs to the RUN's chain, not to whoever ran the sweep. A
// sweep run by an agent that conducts two other sprints (which would make a
// caller-chain request ambiguous and refused) still lands on the run's
// conductor. Conductor review fix, Sprint 791 K4.
func TestReaperRequestIgnoresTheSweepersOwnRoles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv(ask.DirEnv, filepath.Join(home, "ask"))
	t.Setenv("BASHY_ROOM_DIR", filepath.Join(home, "room"))
	t.Setenv("BASHY_SPRINT_DIR", filepath.Join(home, "sprint"))
	t.Setenv("BASHY_PRINCIPAL", "olivia")
	for _, k := range []string{"BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_INSTANCE", "BASHY_SPRINT", "WEAVE_STORY"} {
		t.Setenv(k, "")
	}
	t.Setenv("BASHY_AGENT", "sweeper")
	sprintDir := filepath.Join(home, "sprint")
	if err := os.MkdirAll(sprintDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveQueue(sprintDir, &weaveQueue{Stories: []*weaveStory{{ID: 791}}}); err != nil {
		t.Fatal(err)
	}
	oldSeats := role.SprintSeats
	role.SprintSeats = func(time.Time) ([]role.SprintSeat, error) {
		return []role.SprintSeat{
			{Number: 790, Holder: "sweeper", Liveness: role.LivenessLive},
			{Number: 791, Holder: "conductor-fixture", Liveness: role.LivenessLive},
			{Number: 792, Holder: "sweeper", Liveness: role.LivenessLive},
		}, nil
	}
	t.Cleanup(func() { role.SprintSeats = oldSeats })

	now := time.Now().UTC()
	q := &weaveQueue{Root: "/tmp/repo", Items: []*weaveItem{{
		ID: 3, Title: "flagged work", State: "submitted", ArenaSprint: 791,
		Created: now.Add(-2 * time.Hour), FinishedAt: now.Add(-2 * time.Hour),
	}}}
	weaveReapPass(q, "", "", now)
	pending, err := ask.PendingNeeds()
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending = %d (%v), want 1", len(pending), err)
	}
	if r := pending[0].Approval.Need.RequestRoute; r == nil || r.CurrentLink != "conductor:791" || r.Holder != "conductor-fixture" {
		t.Fatalf("request landed at %+v, want conductor:791", r)
	}
}
