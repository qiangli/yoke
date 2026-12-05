package team_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/team"
	_ "github.com/qiangli/yoke/pkg/weave"
)

func TestTeamReadsSprintBoardAndApprovalDelegation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_SPRINT_DIR", home)
	t.Setenv("BASHY_ASK_DIR", home)
	t.Setenv("BASHY_STEWARD_DIR", filepath.Join(home, "steward"))
	t.Setenv("BASHY_HOST_ID", "team-test-no-seat")
	t.Setenv("BASHY_PRINCIPAL", "dhnt:person/test-owner")
	for _, key := range append(fleet.MarkerEnvs(), "BASHY_INSTANCE", "BASHY_AGENT_ID", "BASHY_AGENT", "WEAVE_AGENT") {
		t.Setenv(key, "")
	}

	write := func(name string, value any) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	manifest := map[string]any{
		"id": 791, "lease": map[string]any{"holder": "conductor-fixture", "at": time.Now()},
	}
	write("queue.json", map[string]any{"stories": []any{manifest}})
	write("delegation.json", map[string]any{"to": "genie", "kinds": []string{"info"}, "sprints": []string{"791"}})
	run := func(args ...string) []byte {
		t.Helper()
		cmd := team.NewTeamCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("team %v: %v\n%s", args, err, out.String())
		}
		return out.Bytes()
	}
	run("add", "architect:791", "--reports-to", "conductor:791")
	chain := func() []team.Link {
		t.Helper()
		var path []team.Link
		out := run("chain", "--from", "architect:791", "--json")
		if err := json.Unmarshal(out, &path); err != nil || len(path) != 5 {
			t.Fatalf("chain: %s (%v)", out, err)
		}
		return path
	}
	path := chain()
	if path[1].Label != "conductor:791" || path[1].Holder != "conductor-fixture" || path[1].Liveness != "live" {
		t.Fatalf("conductor does not reflect the live lease: %+v", path[1])
	}
	if d := path[2].Decides; path[2].Label != "steward" || d == nil || len(d.Kinds) != 1 || d.Kinds[0] != "info" || len(d.Sprints) != 1 || d.Sprints[0] != "791" {
		t.Fatalf("steward does not reflect the existing delegation: %+v", path[2])
	}
	delete(manifest, "lease")
	write("queue.json", map[string]any{"stories": []any{manifest}})
	path = chain()
	if path[1].Label != "conductor:791" || path[1].Holder != "" || path[1].Liveness != "vacant" {
		t.Fatalf("custom role lost its vacant conductor parent: %+v", path[1])
	}
}
