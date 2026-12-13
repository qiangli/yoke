package fleet

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFollowRelocated(t *testing.T) {
	root := filepath.Join(t.TempDir(), "src")
	dest := filepath.Join(root, "github.com", "qiangli", "bashy")
	if err := os.MkdirAll(filepath.Join(dest, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	flat := filepath.Join(root, "bashy")
	script := filepath.Join(flat, "examples", "x.bsh")
	other := filepath.Join(t.TempDir(), "tool")
	if got := followRelocated(script); got != script {
		t.Fatalf("no record: %s, want unchanged", got)
	}
	if err := os.MkdirAll(filepath.Join(root, ".relocated"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".relocated", "bashy"), []byte("github.com/qiangli/bashy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, want := followRelocated(script), filepath.Join(dest, "examples", "x.bsh"); got != want {
		t.Fatalf("followRelocated = %s, want %s", got, want)
	}
	for _, p := range []string{other, "bashy", "--bashsharp", "relative/x.bsh"} {
		if got := followRelocated(p); got != p {
			t.Fatalf("followRelocated(%q) = %q, want unchanged", p, got)
		}
	}
	if err := os.MkdirAll(flat, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := followRelocated(script); got != script {
		t.Fatalf("flat checkout present again: %s, want unchanged", got)
	}
}
