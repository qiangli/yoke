package board

import (
	"bytes"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/fleet/fleettest"
	"github.com/qiangli/yoke/pkg/steward"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboardStewardAndQuota(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASHY_STEWARD_DIR", dir)
	t.Setenv("BASHY_HOME", t.TempDir())
	for file, body := range map[string]string{"session.json": `{"schema_version":"bashy-steward-session-v1","agent":"demo","tool":"example","model":"small","band":4}`, "duty-runs.jsonl": `{"name":"health","exit_status":1}
{"name":"health","exit_status":0}
{"name":"wakeup","timed_out":true}
`} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := NewDashboardCommand([]Source{dashboardSource{}})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--json", "--expand", "steward,quota,sessions,work"})
	err := cmd.Execute()
	if err != nil {
		t.Fatal(err)
	}
	var b Board
	if err := json.Unmarshal(out.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	panels := map[string]PanelView{}
	for _, p := range b.Panels {
		panels[p.ID] = p
	}
	for _, id := range []string{"steward", "quota", "sessions", "work"} {
		if len(panels[id].Columns) == 0 {
			t.Fatal(id)
		}
	}
	p := panels["steward"]
	if len(p.Rows) != 1 || p.Rows[0][4] != "demo" || p.Rows[0][2] != "false" {
		t.Fatal(p)
	}
	var runs []steward.DutyRun
	if err := json.Unmarshal([]byte(p.Rows[0][10]), &runs); err != nil || len(runs) != 2 || runs[0].ExitStatus != 0 || !runs[1].TimedOut {
		t.Fatal(runs, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "journal.jsonl")); !os.IsNotExist(err) {
		t.Fatal("dashboard created journal")
	}
}

func TestDashboardStewardBadge(t *testing.T) {
	fleettest.Ring(t)
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "codex-t", Display: "Codex"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "astra-raw", Display: "Astra", Provider: "openai", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveAgent(fleet.Agent{Name: "reed", Nick: "Reed", Tool: "codex-t", Model: "astra-raw", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}

	b := &Board{dashboard: dashboardInputs{
		seat: []string{"reed", "3", "true", "true", "reed", "codex-t", "astra-raw", "4", "false", "null", "[]"},
	}}
	v := stewardPanel().Build(b)
	if len(v.Badges) != 1 || v.Badges[0] == nil {
		t.Fatalf("badges = %+v", v.Badges)
	}
	got := v.Badges[0]
	if got.Role != "steward" || got.Level != 4 || got.How != "measured" || got.About != "Codex · Astra" || got.Record != "Accepted the first time: not known yet." {
		t.Fatalf("steward badge = %+v", got)
	}

	empty := &Board{dashboard: dashboardInputs{
		seat: []string{"", "0", "false", "false", "", "", "", "0", "false", "null", "[]"},
	}}
	if ev := stewardPanel().Build(empty); len(ev.Badges) != 0 {
		t.Fatalf("empty steward seat must have no badge, got %+v", ev.Badges)
	}
}

func TestIndependentUnknownStewardBadgeHidesIdentity(t *testing.T) {
	fleettest.Ring(t)
	t.Setenv("BASHY_HOME", t.TempDir())
	cat := fleet.New()
	if err := cat.SaveTool(fleet.Tool{Name: "codex-t", Display: "Codex"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveModel(fleet.Model{Name: "astra-raw", Display: "Astra", Provider: "openai", Band: 4, BandSource: fleet.BandMeasured}); err != nil {
		t.Fatal(err)
	}

	const id = "instance:synthetic-private-session-42"
	b := &Board{GeneratedAt: time.Now(), dashboard: dashboardInputs{
		seat: []string{id, "3", "true", "true", id, "", "", "0", "false", "null", "[]"},
	}}
	badge := stewardSeatBadge(b)
	if badge == nil {
		t.Fatal("missing badge")
	}
	if raw, _ := json.Marshal(badge); strings.Contains(string(raw), id) {
		t.Fatalf("A-185 unregistered identity in badge: %s", raw)
	}
	if badge.Name != "Agent" || badge.About != "" || badge.Role != "steward" || badge.Level != 0 || badge.LevelWord != "Level not known" {
		t.Fatalf("unknown steward badge = %+v", badge)
	}

	// Known tool display name is used when the holder is unregistered, without leaking raw ids.
	bKnownTool := &Board{GeneratedAt: time.Now(), dashboard: dashboardInputs{
		seat: []string{id, "3", "true", "true", id, "codex-t", "/private/secret-model", "0", "false", "null", "[]"},
	}}
	tb := stewardSeatBadge(bKnownTool)
	if tb == nil {
		t.Fatal("missing badge for known-tool steward")
	}
	if raw, _ := json.Marshal(tb); strings.Contains(string(raw), id) || strings.Contains(string(raw), "codex-t") || strings.Contains(string(raw), "/private/secret-model") {
		t.Fatalf("A-185 raw identifier leaked in badge: %s", raw)
	}
	if tb.Name != "Codex" || tb.About != "" || tb.Role != "steward" || tb.Level != 0 {
		t.Fatalf("known-tool unknown steward badge = %+v", tb)
	}

	// Known tool and model display names appear without duplicating tool into About.
	bKnownModel := &Board{GeneratedAt: time.Now(), dashboard: dashboardInputs{
		seat: []string{id, "3", "true", "true", id, "codex-t", "astra-raw", "4", "false", "null", "[]"},
	}}
	mb := stewardSeatBadge(bKnownModel)
	if mb == nil || mb.Name != "Codex" || mb.About != "Astra" || mb.Level != 4 || mb.How != "measured" {
		t.Fatalf("known-tool+model unknown steward badge = %+v", mb)
	}
}
