package board

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSprintReadyPanel(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("BASHY_SPRINT_DIR", dir)
	t.Setenv("BASHY_SRC_COMMIT", "unknown")
	const queue = `{"stories":[
 {"id":1,"title":"Feature","column":"done","acceptance":"Try this","thread":[{"kind":"decision","author":"reviewer","body":"reviewer accepted story abc12345: commit 123abcde"}]},
 {"id":2,"column":"done","thread":[{"kind":"tested"}]}
 ]}`
	if err := os.WriteFile(filepath.Join(dir, "queue.json"), []byte(queue), 0600); err != nil {
		t.Fatal(err)
	}
	b, err := Collect(t.Context(), Options{Gauges: true}, []Source{NewSprintSource()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range b.Panels {
		if p.ID == "ready" {
			if len(p.Rows) != 1 || !slices.Equal(p.Rows[0], []string{"1", "Feature", "Try this", "false", "123abcde", "bashy update"}) {
				t.Fatalf("ready rows %v", p.Rows)
			}
			return
		}
	}
	t.Fatalf("missing ready panel: %v", b.Warnings)
}
