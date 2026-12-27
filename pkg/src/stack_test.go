package src_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/src"
)

const stackSelector = "github.com/dhnt/bashy"

// pinStack commits the superproject seed with each submodule gitlink at the
// given commit, the way `git add <submodule>` records a pin bump. Staging the
// worktree drops the gitlinks, so every commit names all of them.
func pinStack(t *testing.T, seed, msg string, pins map[string]string) string {
	t.Helper()
	if _, err := ygit.Add(ygit.AddOptions{RepoPath: seed, All: true}); err != nil {
		t.Fatal(err)
	}
	r, err := gogit.PlainOpen(seed)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := r.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	for path, sha := range pins {
		entry, err := idx.Entry(path)
		if err == index.ErrEntryNotFound {
			entry = idx.Add(path)
		} else if err != nil {
			t.Fatal(err)
		}
		entry.Mode = filemode.Submodule
		entry.Hash = plumbing.NewHash(sha)
	}
	if err := r.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Commit(ygit.CommitOptions{RepoPath: seed, Message: msg, AuthorName: m2AuthorName, AuthorEmail: m2AuthorEmail}); err != nil {
		t.Fatal(err)
	}
	return resolve(t, seed, "HEAD")
}

// stackFixture seeds a superproject with bashy, yoke and an unrelated
// submodule. Its history pins bashy at release, bumps only yoke (still
// pinning release), then moves bashy on to next. The qiangli/bashy seed is
// the bashy sibling itself.
func stackFixture(t *testing.T) (home, seed, release, next, wantPin, tip string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	bashy := filepath.Join(home, "seed", "bashy")
	yoke := filepath.Join(t.TempDir(), "yoke")
	for _, dir := range []string{bashy, yoke} {
		if _, err := ygit.Init(ygit.InitOptions{Path: dir}); err != nil {
			t.Fatal(err)
		}
	}
	writeWork(t, bashy, "main.go", "package main\n")
	release = commitWork(t, bashy, "release")
	writeWork(t, bashy, "main.go", "package main // next\n")
	next = commitWork(t, bashy, "next")
	writeWork(t, yoke, "yoke.go", "package yoke\n")
	yoke1 := commitWork(t, yoke, "yoke one")
	writeWork(t, yoke, "yoke.go", "package yoke // two\n")
	yoke2 := commitWork(t, yoke, "yoke two")

	seed = filepath.Join(home, "seed", filepath.FromSlash(stackSelector))
	if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
		t.Fatal(err)
	}
	modules := ""
	for name, url := range map[string]string{"bashy": bashy, "yoke": yoke, "extra": filepath.Join(home, "no-such-repo")} {
		modules += "[submodule \"" + name + "\"]\n\tpath = " + name + "\n\turl = " + submoduleFixtureURL(url) + "\n"
	}
	writeWork(t, seed, ".gitmodules", modules)
	writeWork(t, seed, "README.md", "stack\n")
	pinStack(t, seed, "pin release", map[string]string{"bashy": release, "yoke": yoke1, "extra": yoke1})
	wantPin = pinStack(t, seed, "bump yoke", map[string]string{"bashy": release, "yoke": yoke2, "extra": yoke1})
	tip = pinStack(t, seed, "pin next", map[string]string{"bashy": next, "yoke": yoke2, "extra": yoke1})
	return
}

func TestFetchStackPinsTheCommitCarryingTheRelease(t *testing.T) {
	home, _, release, next, wantPin, tip := stackFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", release)
	dest := filepath.Join(home, "src", filepath.FromSlash(stackSelector))

	out := runSrc(t, "fetch", stackSelector)
	if !strings.Contains(out, "fetched "+stackSelector+" at "+wantPin[:12]) {
		t.Fatalf("fetch = %s", out)
	}
	if got := resolve(t, dest, "HEAD"); got != wantPin {
		t.Fatalf("stack HEAD = %s, want the newest commit pinning the release %s", got, wantPin)
	}
	if got := readWork(t, dest, "bashy/main.go"); got != "package main\n" {
		t.Fatalf("bashy submodule = %q, want the release tree", got)
	}
	if got := readWork(t, dest, "yoke/yoke.go"); got != "package yoke // two\n" {
		t.Fatalf("yoke submodule = %q, want the pinned tree", got)
	}
	if entries, err := os.ReadDir(filepath.Join(dest, "extra")); err == nil && len(entries) > 0 {
		t.Fatalf("extra submodule was hydrated: %v", entries)
	}
	status := runSrc(t, "status", stackSelector)
	if !strings.Contains(status, "pristine: "+wantPin) || !strings.Contains(status, "state: pristine") {
		t.Fatalf("status = %s", status)
	}

	// A second fetch changes nothing.
	if out := runSrc(t, "fetch", stackSelector); !strings.Contains(out, "(no-op)") {
		t.Fatalf("second fetch = %s", out)
	}
	if got := resolve(t, dest, "HEAD"); got != wantPin {
		t.Fatalf("second fetch moved HEAD to %s", got)
	}

	// The next release moves the stack and its submodules together.
	t.Setenv("BASHY_SRC_COMMIT", next)
	if out, err := layoutCommand("fetch", stackSelector); err == nil ||
		!strings.Contains(err.Error(), "bashy src upgrade "+stackSelector+" "+next) {
		t.Fatalf("fetch at the old release = %s, %v; want the upgrade command", out, err)
	}
	runSrc(t, "upgrade", stackSelector, next)
	if got := resolve(t, dest, "pristine"); got != tip {
		t.Fatalf("pristine after upgrade = %s, want %s", got, tip)
	}
	if got := readWork(t, dest, "bashy/main.go"); got != "package main // next\n" {
		t.Fatalf("bashy submodule after upgrade = %q", got)
	}
	if out := runSrc(t, "fetch", stackSelector); !strings.Contains(out, "(no-op)") {
		t.Fatalf("fetch after upgrade = %s", out)
	}
}

func TestFetchStackRefusesAnUnpinnedRelease(t *testing.T) {
	home, _, _, _, _, _ := stackFixture(t)
	unpinned := strings.Repeat("ab", 20)
	t.Setenv("BASHY_SRC_COMMIT", unpinned)
	_, err := layoutCommand("fetch", stackSelector)
	if err == nil {
		t.Fatal("fetch of a release no stack commit pins succeeded")
	}
	for _, want := range []string{unpinned[:12], "pins the bashy submodule", "BASHY_SRC_COMMIT", "Fix:"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q does not mention %q", err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "src", filepath.FromSlash(stackSelector))); !os.IsNotExist(err) {
		t.Fatalf("a refused fetch left a checkout: %v", err)
	}
}

// The bashy sibling keeps its own pin: the release commit itself.
func TestFetchBashySiblingIsUnchangedByTheStack(t *testing.T) {
	home, _, release, _, _, _ := stackFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", release)
	for _, repo := range []string{"bashy", "github.com/qiangli/bashy"} {
		out := runSrc(t, "fetch", repo)
		if !strings.Contains(out, release[:12]) {
			t.Fatalf("fetch %s = %s", repo, out)
		}
	}
	dest := filepath.Join(home, "src", "github.com", "qiangli", "bashy")
	if got := resolve(t, dest, "HEAD"); got != release {
		t.Fatalf("bashy HEAD = %s, want the release commit %s", got, release)
	}
	if _, err := src.Fetch(home, stackSelector); err != nil {
		t.Fatalf("stack fetch beside the sibling: %v", err)
	}
	if got := resolve(t, dest, "HEAD"); got != release {
		t.Fatalf("stack fetch moved the bashy sibling to %s", got)
	}
}
