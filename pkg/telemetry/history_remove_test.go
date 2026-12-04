package telemetry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoveCommandHistoryKeepsOtherAppsAndStageHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans.jsonl")
	t.Setenv("BASHY_OTEL_SPOOL", path)
	input := `{"cmd_name":"app-alpha","cmd_argv":["app-alpha","--flag"]}` + "\n" +
		`{"cmd_name":"app-beta","duration_ms":5}` + "\n" +
		`{"cmd_name":"apps","stage_name":"build","duration_ms":9}` + "\n"
	if err := os.WriteFile(path, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	n, err := RemoveCommandHistory("app-alpha")
	if err != nil || n != 1 {
		t.Fatalf("removed=%d err=%v", n, err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(got), "app-alpha") || !strings.Contains(string(got), "app-beta") || !strings.Contains(string(got), `"stage_name":"build"`) {
		t.Fatalf("wrong records removed: %s", got)
	}
	if _, err := RemoveCommandHistory("apps"); err == nil {
		t.Fatal("generic apps history must stay")
	}
}
