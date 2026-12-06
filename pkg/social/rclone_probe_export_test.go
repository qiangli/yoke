package social

import (
	"context"
	"sync"
	"testing"
)

// SetRcloneCircleStoreProbeForTest replaces the rclone store probe for the
// test and returns the addresses it was called with.
func SetRcloneCircleStoreProbeForTest(t *testing.T) func() []string {
	t.Helper()
	old := probeRcloneCircleStore
	t.Cleanup(func() { probeRcloneCircleStore = old })
	var mu sync.Mutex
	var calls []string
	probeRcloneCircleStore = func(_ context.Context, address string) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, address)
		return nil
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

// SetGitHubAPIBaseURLForTest points GitHub API requests at a test server.
func SetGitHubAPIBaseURLForTest(t *testing.T, baseURL string) {
	t.Helper()
	old := githubAPIBaseURL
	t.Cleanup(func() { githubAPIBaseURL = old })
	githubAPIBaseURL = baseURL
}
