package feed

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Within the window a Git store is read from its local clone: a file that
// reached the remote since the last fetch waits for the next one, while a
// file still pending (held) is visited, and so reported, on every call.
func TestGitStoreWindowSkipsOnlyTheFetch(t *testing.T) {
	root := gitTestEnv(t)
	store := filepath.Join(root, "circle.git")
	runGitTest(t, "init", "--bare", "--initial-branch=discussion", store)
	ctx := t.Context()
	put := func(name string) {
		t.Helper()
		if err := PutGitStoreFile(ctx, store, "rooms/r1/msg/"+name+".json", []byte(`{"body":"`+name+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	visit := func(window time.Duration) []string {
		t.Helper()
		var got []string
		err := VisitStoreFilesWithin(ctx, store, "rooms", 1024, window, func(path string, _ []byte) error {
			got = append(got, filepath.Base(path))
			if path == "rooms/r1/msg/held.json" {
				return ErrStoreFilePending
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(got)
		return got
	}

	put("held")
	put("first")
	if got := visit(time.Hour); !slices.Equal(got, []string{"first.json", "held.json"}) {
		t.Fatalf("first call (no clone yet, so it fetches) visited %v", got)
	}
	put("late")
	if got := visit(time.Hour); !slices.Equal(got, []string{"held.json"}) {
		t.Fatalf("inside the window visited %v; want only the held file, from the local clone", got)
	}
	if got := visit(0); !slices.Equal(got, []string{"held.json", "late.json"}) {
		t.Fatalf("with no window visited %v; want the held file and the late file", got)
	}

	// The window runs from the last successful fetch.
	base, err := gitStoreDir(store)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(filepath.Join(base, "refreshed"), old, old); err != nil {
		t.Fatal(err)
	}
	put("later")
	if got := visit(time.Hour); !slices.Equal(got, []string{"held.json", "later.json"}) {
		t.Fatalf("after the window visited %v; want a fetch", got)
	}
}

// A failed fetch is not recorded, so the next call tries the remote again.
func TestGitStoreFailedFetchIsNotRecorded(t *testing.T) {
	root := gitTestEnv(t)
	missing := filepath.Join(root, "missing.git")
	for range 2 {
		if err := VisitStoreFilesWithin(t.Context(), missing, "rooms", 1024, time.Hour, func(string, []byte) error { return nil }); err == nil {
			t.Fatal("want the unreachable store reported on every call")
		}
	}
	base, err := gitStoreDir(missing)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "refreshed")); !os.IsNotExist(err) {
		t.Fatalf("a failed fetch was recorded: %v", err)
	}
}
