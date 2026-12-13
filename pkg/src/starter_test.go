package src_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	ygit "github.com/qiangli/yoke/git"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/src"
)

func starterFixture(t *testing.T) (home, seed, release string, catalog *fleet.Catalog) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("BASHY_HOME", home)
	t.Setenv("BASHY_OFFLINE", "1")
	seed = filepath.Join(home, "seed", "bashy")
	if _, err := ygit.Init(ygit.InitOptions{Path: seed}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, seed, "examples/club/upstream.txt", "first release\n")
	writeWork(t, seed, "examples/club/local.txt", "starter copy\n")
	writeWork(t, seed, "unrelated.txt", "outside the example\n")
	release = commitWork(t, seed, "first release")
	t.Setenv("BASHY_SRC_COMMIT", release)
	catalog = fleet.New(fleet.WithRoot(filepath.Join(home, "registry")), fleet.WithoutCloudOverlay())
	return
}

func runSrc(t *testing.T, args ...string) string {
	t.Helper()
	var output bytes.Buffer
	cmd := src.NewSrcCmd()
	cmd.SetOut(&output)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	return output.String()
}

func TestStarterImportAndUpgrade(t *testing.T) {
	home, seed, first, catalog := starterFixture(t)
	// The directory is ahead of the running binary. Pristine must still
	// contain the pinned release, with this working edit kept separately.
	writeWork(t, seed, "examples/club/local.txt", "my club\n")
	if err := catalog.SaveApp(fleet.App{Name: "my-club", Type: fleet.AppTypeShaped, Source: filepath.Join(seed, "examples", "club")}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(src.SrcDir(home), "local", "my-club")
	if got := runSrc(t, "status", "my-club"); !strings.Contains(got, "examples/club at "+first) || !strings.Contains(got, "state: modified") {
		t.Fatalf("status = %s", got)
	}
	writeWork(t, dir, "notes.txt", "my notes\n")
	commitWork(t, dir, "keep my notes")

	writeWork(t, seed, "examples/club/local.txt", "starter copy\n")
	writeWork(t, seed, "examples/club/upstream.txt", "second release\n")
	second := commitWork(t, seed, "second release")
	if got := runSrc(t, "upgrade", "my-club", second); !strings.Contains(got, "upgraded my-club") {
		t.Fatalf("upgrade = %s", got)
	}
	if got := readWork(t, dir, "upstream.txt"); got != "second release\n" {
		t.Fatalf("upstream file = %q", got)
	}
	if got := runSrc(t, "diff", "my-club", "--base", "pristine"); !strings.Contains(got, "+my club") || !strings.Contains(got, "+my notes") || strings.Contains(got, "upstream.txt") || strings.Contains(got, "unrelated.txt") {
		t.Fatalf("diff = %s", got)
	}

	base, head := resolve(t, dir, "pristine"), resolve(t, dir, "HEAD")
	writeWork(t, seed, "examples/club/local.txt", "upstream conflicts\n")
	third := commitWork(t, seed, "conflicting release")
	paths, err := src.Upgrade(home, "my-club", third)
	if err == nil || !strings.Contains(err.Error(), "bashy src diff") || len(paths) != 1 || paths[0] != "local.txt" {
		t.Fatalf("conflict = %v, %v", paths, err)
	}
	if resolve(t, dir, "pristine") != base || resolve(t, dir, "HEAD") != head || readWork(t, dir, "local.txt") != "my club\n" {
		t.Fatal("conflict moved the pins or changed local files")
	}
}

func TestStarterLegacyRequiresExplicitAdoption(t *testing.T) {
	home, _, first, catalog := starterFixture(t)
	legacy := t.TempDir()
	writeWork(t, legacy, "upstream.txt", "first release\n")
	writeWork(t, legacy, "local.txt", "starter copy\n")
	if err := catalog.SaveApp(fleet.App{Name: "club", Type: fleet.AppTypeShaped, Source: legacy}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(src.SrcDir(home), "club")
	base := resolve(t, dir, "pristine")
	writeWork(t, dir, "local.txt", "legacy local change\n")
	head := commitWork(t, dir, "legacy local change")
	if got := runSrc(t, "status", "club"); !strings.Contains(got, "no lineage") || !strings.Contains(got, "--adopt") {
		t.Fatalf("status = %s", got)
	}
	dir = filepath.Join(src.SrcDir(home), "local", "club")
	if _, err := src.Upgrade(home, "club", first); err == nil || !strings.Contains(err.Error(), "no lineage") {
		t.Fatalf("upgrade error = %v", err)
	}
	if resolve(t, dir, "pristine") != base || resolve(t, dir, "HEAD") != head {
		t.Fatal("lineage-less tree was rewritten")
	}
	runSrc(t, "upgrade", "club", first, "--adopt", "examples/club")
	if got := runSrc(t, "status", "club"); !strings.Contains(got, "examples/club at "+first) || strings.Contains(got, "no lineage") {
		t.Fatalf("adopted status = %s", got)
	}
	if got := readWork(t, dir, "local.txt"); got != "legacy local change\n" {
		t.Fatalf("adopted local file = %q", got)
	}
}
