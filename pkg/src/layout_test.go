package src_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/core/fleet"
	"github.com/qiangli/yoke/pkg/src"
)

func setOrigin(t *testing.T, dir, url string) {
	t.Helper()
	r, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	if remote, err := r.Remote("origin"); err == nil {
		if err := r.DeleteRemote(remote.Config().Name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{url}}); err != nil {
		t.Fatal(err)
	}
}

func layoutCommand(args ...string) (string, error) {
	cmd := src.NewSrcCmd()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return output.String(), err
}

func TestSrcLayoutMigratesByRemoteAndKeepsSameNamesSeparate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	seed := filepath.Join(home, "seed", "bashy")
	if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, seed, "README.md", "pinned bashy\n")
	sha := commitWork(t, seed, "pinned bashy")
	t.Setenv("BASHY_SRC_COMMIT", sha)

	runSrc(t, "fetch", "bashy")
	canonical := filepath.Join(home, "src", "github.com", "qiangli", "bashy")
	if got := resolve(t, canonical, "HEAD"); got != sha {
		t.Fatalf("canonical HEAD = %s, want %s", got, sha)
	}
	legacy := filepath.Join(home, "src", "bashy")
	if _, err := ygit.Clone(ygit.CloneOptions{URL: seed, Path: legacy}); err != nil {
		t.Fatal(err)
	}
	setOrigin(t, legacy, "git@github.com:dhnt/bashy.git")
	if _, _, err := ygit.Branch(ygit.BranchOptions{RepoPath: legacy, Name: "pristine"}); err != nil {
		t.Fatal(err)
	}
	fork := filepath.Join(home, "src", "github.com", "dhnt", "bashy")
	if out := runSrc(t, "show", "self"); !strings.Contains(out, "checkout: "+fork) {
		t.Fatalf("show = %s", out)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("flat checkout remains: %v", err)
	}
	if out := runSrc(t, "fetch", "github.com/dhnt/bashy"); !strings.Contains(out, fork) {
		t.Fatalf("fetch of the explicit path = %s", out)
	}

	if out := runSrc(t, "status"); !strings.Contains(out, canonical) || !strings.Contains(out, fork) {
		t.Fatalf("status does not list both checkouts: %s", out)
	}
	runSrc(t, "branch", "github.com/dhnt/bashy", "topic")
	writeWork(t, fork, "README.md", "fork change\n")
	writeWork(t, fork, "internal/agentos/confirm.go", "package agentos\n")
	commitWork(t, fork, "fork topic commit")
	if out := runSrc(t, "diff", "github.com/dhnt/bashy"); !strings.Contains(out, "+fork change") {
		t.Fatalf("diff = %s", out)
	}
	if out := runSrc(t, "log", "github.com/dhnt/bashy"); !strings.Contains(out, "fork topic commit") {
		t.Fatalf("log = %s", out)
	}
	const selector = "github.com/dhnt/bashy"
	if _, err := src.RequireManagedCheckout(home, selector, fork); err != nil {
		t.Fatalf("RequireManagedCheckout(%s): %v", selector, err)
	}
	pr, err := src.OpenPR(home, selector, "topic", "Fork change", "echo src-gate-ran")
	if err != nil || pr.Repo != selector || pr.TestResult != "pass" || !strings.Contains(pr.TestOutput, "src-gate-ran") {
		t.Fatalf("OpenPR(%s) = %+v, %v", selector, pr, err)
	}
	patch, err := src.ExportPatch(home, pr.ID)
	if err != nil || !strings.Contains(patch, "+fork change") {
		t.Fatalf("ExportPatch(%s) = %q, %v", pr.ID, patch, err)
	}
	patchFile := filepath.Join(t.TempDir(), "fork.patch")
	if err := os.WriteFile(patchFile, []byte(patch), 0o644); err != nil {
		t.Fatal(err)
	}
	if imported, err := src.ApplyPatch(home, selector, patchFile, "Import fork change"); err != nil || imported.Repo != selector {
		t.Fatalf("ApplyPatch(%s) = %+v, %v", selector, imported, err)
	}
	approval := src.ApprovalRecord{Repo: "github.com/qiangli/bashy", Paths: []string{""}, Reason: "reviewed"}
	if _, err := src.WriteApproval(home, approval); err != nil {
		t.Fatal(err)
	}
	if _, err := src.MergePR(home, pr.ID); err == nil || !strings.Contains(err.Error(), "protected path(s)") {
		t.Fatalf("MergePR with canonical approval = %v, want a protected path refusal", err)
	}
	approval.Repo = selector
	if _, err := src.WriteApproval(home, approval); err != nil {
		t.Fatal(err)
	}
	if merged, err := src.MergePR(home, pr.ID); err != nil || !merged.TouchedProtected {
		t.Fatalf("MergePR with fork approval = %+v, %v", merged, err)
	}
	if got := resolve(t, canonical, "HEAD"); got != sha {
		t.Fatalf("canonical checkout changed to %s", got)
	}
}

func TestSrcLayoutDirtyLegacyRefusesToMove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	legacy := filepath.Join(home, "src", "yoke")
	if _, err := ygit.Init(ygit.InitOptions{Path: legacy}); err != nil {
		t.Fatal(err)
	}
	setOrigin(t, legacy, "https://github.com/qiangli/yoke.git")
	writeWork(t, legacy, "README.md", "committed\n")
	head := commitWork(t, legacy, "committed")
	t.Setenv("BASHY_SRC_COMMIT", head)
	writeWork(t, legacy, "README.md", "staged\n")
	if _, err := ygit.Add(ygit.AddOptions{RepoPath: legacy, All: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, legacy, "scratch.txt", "untracked\n")
	target := destOf(home)

	for _, args := range [][]string{
		{"show", "dag"}, {"status", "yoke"}, {"fetch", "yoke"}, {"branch", "yoke", "topic"},
		{"log", "yoke"}, {"diff", "yoke"},
	} {
		_, err := layoutCommand(args...)
		for _, want := range []string{"checkout stays", "working tree is not clean", "README.md", "scratch.txt", "mkdir -p", "&& mv", target} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v error = %v, want %q", args, err, want)
			}
		}
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("destination was created: %v", err)
	}
	if got := readWork(t, legacy, "README.md"); got != "staged\n" {
		t.Fatalf("legacy README = %q", got)
	}
	if got := readWork(t, legacy, "scratch.txt"); got != "untracked\n" {
		t.Fatalf("legacy scratch = %q", got)
	}
	commitWork(t, legacy, "finish work")
	if out := runSrc(t, "log", "yoke"); !strings.Contains(out, "finish work") {
		t.Fatalf("log following migration = %s", out)
	}
}

func TestSrcLayoutPrivateRemoteUsesDeclaredIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	seed := filepath.Join(t.TempDir(), "work")
	if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, seed, "README.md", "private\n")
	sha := commitWork(t, seed, "private")
	runSrc(t, "fetch", "project", "--from", seed, "--upstream", "ssh://git@example.com:2222/team/repo.git")
	dest := filepath.Join(home, "src", "example.com", "team", "repo")
	if got := resolve(t, dest, "HEAD"); got != sha {
		t.Fatalf("private HEAD = %s, want %s", got, sha)
	}
	for _, name := range []string{"project", "example.com/team/repo"} {
		if out := runSrc(t, "status", name); !strings.Contains(out, dest) {
			t.Fatalf("status %s = %s", name, out)
		}
		if !src.IsPrivate(home, name) {
			t.Fatalf("%s did not resolve to the private declaration", name)
		}
	}
}

func TestSrcLayoutRefusesOccupiedDestination(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	legacy := filepath.Join(home, "src", "scratch")
	if _, err := ygit.Init(ygit.InitOptions{Path: legacy}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, legacy, "README.md", "legacy\n")
	head := commitWork(t, legacy, "legacy")
	dest := filepath.Join(home, "src", "local", "scratch")
	writeWork(t, dest, "README.md", "occupied\n")

	if _, err := layoutCommand("log", "scratch"); err == nil || !strings.Contains(err.Error(), "destination already exists") {
		t.Fatalf("log = %v, want occupied destination error", err)
	}
	if got := readWork(t, dest, "README.md"); got != "occupied\n" {
		t.Fatalf("destination file = %q", got)
	}
	if got := resolve(t, legacy, "HEAD"); got != head {
		t.Fatalf("legacy checkout changed to %s", got)
	}
	if err := os.Remove(filepath.Join(dest, "README.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dest); err != nil {
		t.Fatal(err)
	}
	runSrc(t, "log", "scratch")
	if got := resolve(t, dest, "HEAD"); got != head {
		t.Fatalf("migrated HEAD = %s, want %s", got, head)
	}
}

func TestSrcFetchExplicitBashyOwnersFromSeeds(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	for _, owner := range []string{"dhnt", "qiangli"} {
		module := "github.com/" + owner + "/bashy"
		seed := filepath.Join(home, "seed", filepath.FromSlash(module))
		if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
			t.Fatal(err)
		}
		writeWork(t, seed, "README.md", owner+"\n")
		sha := commitWork(t, seed, "seed "+owner)
		t.Setenv("BASHY_SRC_COMMIT", sha)
		runSrc(t, "fetch", module)
		dest := filepath.Join(home, "src", filepath.FromSlash(module))
		if got := resolve(t, dest, "HEAD"); got != sha {
			t.Fatalf("%s HEAD = %s, want %s", owner, got, sha)
		}
	}
}

// An older release fetched both the flat checkout and the new-layout one at
// the same commit: the flat one is set aside, and a command registered
// against it keeps running from the new location (Sprint 849, rc.51 -> rc.56
// upgrade of the dev box).
func TestSrcLayoutRetiresDuplicateLegacyCheckout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	legacy := filepath.Join(home, "src", "scratch")
	if _, err := ygit.Init(ygit.InitOptions{Path: legacy}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, legacy, "tool.bsh", "echo hi\n")
	head := commitWork(t, legacy, "legacy")
	dest := filepath.Join(home, "src", "local", "scratch")
	if _, err := gogit.PlainClone(dest, false, &gogit.CloneOptions{URL: legacy}); err != nil {
		t.Fatal(err)
	}
	registered := fleet.Command{Name: "tool", Exec: []string{"bashy", "--bashsharp", filepath.Join(legacy, "tool.bsh")}}

	runSrc(t, "log", "scratch")
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy checkout still at %s: %v", legacy, err)
	}
	if _, err := os.Stat(legacy + ".legacy-" + head[:12]); err != nil {
		t.Fatalf("legacy checkout not set aside: %v", err)
	}
	argv := registered.Argv("/bin/bashy", "", nil)
	if want := filepath.Join(dest, "tool.bsh"); argv[2] != want {
		t.Fatalf("registered argv = %q, want it to follow the move to %s", argv, want)
	}
	if got := resolve(t, dest, "HEAD"); got != head {
		t.Fatalf("destination HEAD = %s, want %s", got, head)
	}
}

func TestSrcLayoutKeepsDifferingDuplicateAndNamesTheFix(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BASHY_HOME", home)
	legacy := filepath.Join(home, "src", "scratch")
	if _, err := ygit.Init(ygit.InitOptions{Path: legacy}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, legacy, "README.md", "legacy\n")
	commitWork(t, legacy, "legacy")
	dest := filepath.Join(home, "src", "local", "scratch")
	if _, err := gogit.PlainClone(dest, false, &gogit.CloneOptions{URL: legacy}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, legacy, "README.md", "local edit\n")

	_, err := layoutCommand("log", "scratch")
	if err == nil || !strings.Contains(err.Error(), "differs") || !strings.Contains(err.Error(), "mv ") {
		t.Fatalf("log = %v, want a refusal naming the fix", err)
	}
	if got := readWork(t, legacy, "README.md"); got != "local edit\n" {
		t.Fatalf("legacy work changed: %q", got)
	}
}
