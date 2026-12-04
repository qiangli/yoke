package dag

import (
	"fmt"
	"os"
	"testing"
)

// TestMain points the whole package at a throwaway dag cache. Without it every
// test that runs a dag file from a temporary directory journaled that run into
// the developer's real cache, one document per temporary path: 22,795 of them
// on one dev box, which made the sprint board's dag panel take 7-20 s per
// refresh. A test that needs its own cache still sets DAG_CACHE_DIR itself.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "dag-test-cache-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "dag tests: temp cache:", err)
		os.Exit(2)
	}
	_ = os.Setenv("DAG_CACHE_DIR", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
