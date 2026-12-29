package fleet

import (
	"io/fs"
	"slices"
	"testing"
	"testing/fstest"
)

// The shipped catalog has two sources and must read as one tree: a walk from
// the top finds the nouns of both.
func TestShippedFSIsOneTree(t *testing.T) {
	if err := fstest.TestFS(baselineFS, "baseline/tools/codex.yaml", "baseline/services/loom.yaml"); err != nil {
		t.Fatal(err)
	}
	entries, err := fs.ReadDir(baselineFS, baselineRoot)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"adapters", "agents", "infra", "models", "plans", "rosters", "services", "tools"}
	if !slices.Equal(got, want) {
		t.Fatalf("baseline holds %v, want %v", got, want)
	}
}
