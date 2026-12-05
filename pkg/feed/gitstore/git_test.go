package gitstore

import (
	"slices"
	"strings"
	"testing"
)

// A host with no git gets the cause and the fix, not a bare PATH error.
func TestMissingGitNamesTheFix(t *testing.T) {
	old := Bin
	Bin = func() string { return "git-that-is-not-installed" }
	t.Cleanup(func() { Bin = old })
	_, err := gitBin()
	if err == nil || !strings.HasPrefix(err.Error(), "git-store-no-git:") || !strings.Contains(err.Error(), "then retry") {
		t.Fatalf("missing git: %v", err)
	}
}

// The store runs the git Bin names, not whatever "git" is on PATH.
func TestStoreRunsTheProvisionedGit(t *testing.T) {
	bin, err := gitBin()
	if err != nil {
		t.Fatal(err)
	}
	if want := Bin(); bin != want && !strings.HasSuffix(bin, want) {
		t.Fatalf("store git = %q, provisioned git = %q", bin, want)
	}
}

// A stored message path is longer than Windows allows by default.
func TestWindowsStoreCommandsAllowLongPaths(t *testing.T) {
	args := []string{"add", "--", "rooms/room/msg/id.json"}
	if got := platformArgs("windows", args); !slices.Equal(got, append([]string{"-c", "core.longpaths=true"}, args...)) {
		t.Fatalf("windows args = %q", got)
	}
	if got := platformArgs("linux", args); !slices.Equal(got, args) {
		t.Fatalf("linux args = %q", got)
	}
}
