package board

import (
	"bytes"
	"encoding/json"
	"github.com/qiangli/yoke/pkg/steward"
	"os"
	"path/filepath"
	"testing"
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
