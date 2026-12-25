package src_test

import (
	"os"
	"path/filepath"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/src"
)

// examplesFixture seeds bashy with three releases: examples/ as plain files,
// then as a submodule, then as the submodule moved on.
func examplesFixture(t *testing.T) (home string, plain, first, second string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	seed := filepath.Join(home, "seed", "bashy")
	examples := filepath.Join(t.TempDir(), "examples")
	for _, dir := range []string{seed, examples} {
		if _, err := ygit.Init(ygit.InitOptions{Path: dir}); err != nil {
			t.Fatal(err)
		}
	}
	writeWork(t, seed, "main.go", "package main\n")
	writeWork(t, seed, ".gitignore", "build/\n")
	writeWork(t, seed, "examples/club/upstream.txt", "plain\n")
	writeWork(t, seed, "examples/club/local.txt", "starter copy\n")
	plain = commitWork(t, seed, "plain folder")

	writeWork(t, examples, "club/upstream.txt", "submodule one\n")
	writeWork(t, examples, "club/local.txt", "starter copy\n")
	ex1 := commitWork(t, examples, "one")
	writeWork(t, examples, "club/upstream.txt", "submodule two\n")
	ex2 := commitWork(t, examples, "two")

	if err := os.RemoveAll(filepath.Join(seed, "examples")); err != nil {
		t.Fatal(err)
	}
	writeWork(t, seed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = "+filepath.ToSlash(examples)+"\n")
	first = pinStack(t, seed, "examples as a submodule", map[string]string{"examples": ex1})
	second = pinStack(t, seed, "move examples", map[string]string{"examples": ex2})
	return
}

func TestFetchBashyFillsTheExamples(t *testing.T) {
	home, _, first, _ := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", first)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "submodule one\n" {
		t.Fatalf("examples = %q", got)
	}
	// A repeated fetch finishes a checkout whose examples are missing.
	if err := os.RemoveAll(filepath.Join(dir, "examples")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git", "modules")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "examples"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "submodule one\n" {
		t.Fatalf("examples after a repeated fetch = %q", got)
	}
}

func TestUpgradeBashyAcrossTheExamplesMove(t *testing.T) {
	home, plain, first, second := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	// An ignored build output must neither block the move nor be lost.
	writeWork(t, dir, "examples/club/build/out", "built\n")
	for _, step := range []struct{ commit, want string }{
		{first, "submodule one\n"}, {second, "submodule two\n"},
	} {
		if _, err := src.Upgrade(home, "bashy", step.commit); err != nil {
			t.Fatal(err)
		}
		if got := readWork(t, dir, "examples/club/upstream.txt"); got != step.want {
			t.Fatalf("examples at %s = %q, want %q", step.commit, got, step.want)
		}
		if _, entries, err := ygit.Status(dir); err != nil || len(entries) != 0 {
			t.Fatalf("status after the move = %v, %v", entries, err)
		}
	}
	if got := readWork(t, dir, "examples/club/build/out"); got != "built\n" {
		t.Fatalf("ignored output = %q", got)
	}
}

func TestStarterUpgradeAcrossTheExamplesMove(t *testing.T) {
	home, plain, first, second := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	checkout, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	catalog := fleet.New(fleet.WithRoot(filepath.Join(home, "registry")), fleet.WithoutCloudOverlay())
	if err := catalog.SaveApp(fleet.App{Name: "my-club", Type: fleet.AppTypeShaped, Source: filepath.Join(checkout, "examples", "club")}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(src.SrcDir(home), "local", "my-club")
	writeWork(t, dir, "local.txt", "my club\n")
	commitWork(t, dir, "my change")
	for _, step := range []struct{ commit, want string }{
		{first, "submodule one\n"}, {second, "submodule two\n"},
	} {
		if _, err := src.Upgrade(home, "my-club", step.commit); err != nil {
			t.Fatal(err)
		}
		if got := readWork(t, dir, "upstream.txt"); got != step.want {
			t.Fatalf("upstream file at %s = %q, want %q", step.commit, got, step.want)
		}
		if got := readWork(t, dir, "local.txt"); got != "my club\n" {
			t.Fatalf("my change = %q", got)
		}
	}
}

func TestStarterImportFromTheExamplesSubmodule(t *testing.T) {
	home, _, first, second := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", first)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	checkout, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	catalog := fleet.New(fleet.WithRoot(filepath.Join(home, "registry")), fleet.WithoutCloudOverlay())
	if err := catalog.SaveApp(fleet.App{Name: "my-club", Type: fleet.AppTypeShaped, Source: filepath.Join(checkout, "examples", "club")}); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Upgrade(home, "my-club", second); err != nil {
		t.Fatal(err)
	}
	if got := readWork(t, filepath.Join(src.SrcDir(home), "local", "my-club"), "upstream.txt"); got != "submodule two\n" {
		t.Fatalf("upstream file = %q", got)
	}
}
