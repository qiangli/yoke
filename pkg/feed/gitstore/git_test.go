package gitstore

import (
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
