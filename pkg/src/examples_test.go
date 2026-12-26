package src_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

// Case 5: offline with no cached copy, the error names the fix and no
// examples land in the checkout.
func TestFetchExamplesOfflineWithoutCacheNamesTheFix(t *testing.T) {
	home, _, first, _ := examplesFixture(t)
	seed := filepath.Join(home, "seed", "bashy")
	res, err := ygit.Exec(context.Background(), seed, []string{"ls-tree", first, "examples"})
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(res.Stdout)
	if len(fields) < 3 {
		t.Fatalf("ls-tree examples = %q", res.Stdout)
	}
	writeWork(t, seed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = https://example.invalid/examples.git\n")
	remote := pinStack(t, seed, "examples at a remote URL", map[string]string{"examples": fields[2]})
	home2 := t.TempDir()
	t.Setenv("BASHY_HOME", home2)
	if err := os.MkdirAll(filepath.Join(home2, "seed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Clone(ygit.CloneOptions{URL: seed, Path: filepath.Join(home2, "seed", "bashy")}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_SRC_COMMIT", remote)
	_, err = src.Fetch(home2, "bashy")
	if err == nil || !strings.Contains(err.Error(), "Fix: run `bashy src fetch bashy` again while online") {
		t.Fatalf("offline fetch error = %v", err)
	}
	dir, err := src.ResolveCheckout(home2, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "examples", "club", "upstream.txt")); !os.IsNotExist(err) {
		t.Fatalf("examples landed despite the refusal: %v", err)
	}
}

// Case 6: changed content in the submodule is refused, never silently kept.
func TestFetchExamplesChangedContentIsRefused(t *testing.T) {
	home, _, first, _ := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", first)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/club/upstream.txt", "tampered\n")
	_, err = src.Fetch(home, "bashy")
	if err == nil || !strings.Contains(err.Error(), "Fix:") {
		t.Fatalf("changed content fetch error = %v", err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "tampered\n" {
		t.Fatalf("changed content = %q, want it left as it was", got)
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

// (a) The refusal: nothing moved, folders and Fix: named, also when the
// commit touches files inside and outside examples/.
func TestExamplesMoveRefusalNamesFoldersAndFix(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/club/local.txt", "mine\n")
	writeWork(t, dir, "main.go", "package main // mine\n")
	tip := commitWork(t, dir, "my change")
	_, err = src.Upgrade(home, "bashy", first)
	if err == nil || !strings.Contains(err.Error(), "examples/club") || !strings.Contains(err.Error(), "Fix:") {
		t.Fatalf("refusal = %v", err)
	}
	if got, err := ygit.ResolveCommit(dir, "HEAD"); err != nil || got != tip {
		t.Fatalf("refused, yet moved: %s %v", got, err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "plain\n" {
		t.Fatalf("examples after refusal = %q", got)
	}
}

// followExamplesMoveFix runs the refusal's commands as printed: the
// app registration through its SaveApp engine, then every git line taken
// out of the error text and run through yoke's own git.
func followExamplesMoveFix(t *testing.T, home, dir string, refusal error) string {
	t.Helper()
	if refusal == nil {
		t.Fatal("no refusal to follow")
	}
	text := refusal.Error()
	name := "my-club"
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "bashy app add ") {
			if f := strings.Fields(line); len(f) > 3 {
				name = f[3]
			}
		}
	}
	catalog := fleet.New(fleet.WithRoot(filepath.Join(home, "registry")), fleet.WithoutCloudOverlay())
	if err := catalog.SaveApp(fleet.App{Name: name, Type: fleet.AppTypeShaped, Source: filepath.Join(dir, "examples", "club")}); err != nil {
		t.Fatal(err)
	}
	run := func(args []string) string {
		t.Helper()
		res, err := ygit.Exec(context.Background(), dir, args)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("git %v: %s", args, res.Stderr)
		}
		return res.Stdout
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "git -C ") {
			continue
		}
		if i := strings.Index(line, " # only"); i >= 0 {
			if _, entries, err := ygit.Status(dir); err != nil || len(entries) == 0 {
				continue
			} else {
				line = line[:i]
			}
		}
		fields := splitQuoted(line)
		// fields: git -C DIR rest...
		args := fields[3:]
		if i := indexOf(args, ">"); i >= 0 {
			// The printed diff is pathspec-limited; yoke's diff of two
			// commits is not, so keep only the examples/ sections.
			patch := args[i+1]
			full, err := ygit.DiffCommits(dir, args[1], args[2])
			if err != nil {
				t.Fatalf("diff for the patch: %v", err)
			}
			var kept []string
			keep := false
			for _, line := range strings.Split(full, "\n") {
				if strings.HasPrefix(line, "diff --git ") {
					keep = strings.Contains(line, " examples/") || strings.Contains(line, " b/examples/")
				}
				if keep {
					kept = append(kept, line)
				}
			}
			if err := os.WriteFile(patch, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		run(args)
	}
	return filepath.Join(src.SrcDir(home), "local", name)
}


func splitQuoted(line string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range line {
		switch {
		case r == '"':
			inQuote = !inQuote
		case r == ' ' && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

func indexOf(xs []string, want string) int {
	for i, x := range xs {
		if x == want {
			return i
		}
	}
	return -1
}

// (b) The commands work as written: both upgrades succeed, the starter
// keeps the change and its run permission, and a change outside examples/
// is still in local.
func TestExamplesMoveFixCommandsWorkEndToEnd(t *testing.T) {
	home, plain, first, second := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/club/local.txt", "mine\n")
	writeWork(t, dir, "examples/club/run.sh", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(dir, "examples/club/run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "main.go", "package main // mine\n")
	commitWork(t, dir, "my change")
	_, refusalErr := src.Upgrade(home, "bashy", first)
	if refusalErr == nil {
		t.Fatal("upgrade was not refused")
	}
	starter := followExamplesMoveFix(t, home, dir, refusalErr)
	if _, err := src.Upgrade(home, "bashy", first); err != nil {
		t.Fatalf("upgrade to first after the fix: %v", err)
	}
	if _, err := src.Upgrade(home, "bashy", second); err != nil {
		t.Fatalf("upgrade to second after the fix: %v", err)
	}
	if got := readWork(t, starter, "local.txt"); got != "mine\n" {
		t.Fatalf("change in own starter = %q", got)
	}
	st, err := os.Stat(filepath.Join(starter, "run.sh"))
	if err != nil || st.Mode()&0o100 == 0 {
		t.Fatalf("run permission in own starter: %v %v", st, err)
	}
	if got := readWork(t, dir, "main.go"); got != "package main // mine\n" {
		t.Fatalf("change outside examples/ in local = %q", got)
	}
	if _, entries, err := ygit.Status(dir); err != nil || len(entries) != 0 {
		t.Fatalf("status = %v %v", entries, err)
	}
}

// A per-principal version line carrying such a commit is kept across the
// move: nothing on the line is lost, whatever the upgrade does with it.
func TestPrincipalLineExamplesChangeIsKeptAcrossTheMove(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/club/local.txt", "mine\n")
	tip := commitWork(t, dir, "my change")
	if res, err := ygit.Exec(context.Background(), dir, []string{"update-ref", "refs/shaping/owner/line", tip}); err != nil || res.ExitCode != 0 {
		t.Fatalf("create version line: %v %q", err, res.Stderr)
	}
	if _, err := src.Upgrade(home, "bashy", first); err == nil || !strings.Contains(err.Error(), "version line owner") {
		t.Fatalf("person was told: %v", err)
	}
	got, err := ygit.ResolveCommit(dir, "refs/shaping/owner/line")
	if err != nil {
		t.Fatal(err)
	}
	if got != tip {
		t.Fatalf("version line moved from %s to %s; its change must be kept", tip, got)
	}
	res, err := ygit.Exec(context.Background(), dir, []string{"show", tip + ":examples/club/local.txt"})
	if err != nil || res.Stdout != "mine\n" {
		t.Fatalf("change on the line = %q %v", res.Stdout, err)
	}
}

// Online, a failed download of the pinned examples likewise changes
// nothing: the refusal comes before the move.
func TestUpgradeFailedDownloadChangesNothing(t *testing.T) {
	home, plain, _, second := examplesFixture(t)
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(home, "seed", "bashy")
	writeWork(t, seed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = https://example.invalid/examples.git\n")
	remote := pinStack(t, seed, "remote", map[string]string{"examples": "1111111111111111111111111111111111111111"})
	t.Setenv("BASHY_OFFLINE", "0")
	_, err = src.Upgrade(home, "bashy", remote)
	if err == nil || !strings.Contains(err.Error(), "Fix:") {
		t.Fatalf("failed download error = %v", err)
	}
	if got, err := ygit.ResolveCommit(dir, "HEAD"); err != nil || got != plain {
		t.Fatalf("checkout moved on a failed download: %s %v", got, err)
	}
	if got := readWork(t, dir, "examples/club/upstream.txt"); got != "plain\n" {
		t.Fatalf("examples after failed download = %q", got)
	}
	_ = second
}

// For the stack checkout too, the pinned examples are fetched before
// anything moves: offline without them, the stack stays where it was.
func TestStackOfflineUpgradeChangesNothing(t *testing.T) {
	home, plain, _, _ := examplesFixture(t)
	bashySeed := filepath.Join(home, "seed", "bashy")
	writeWork(t, bashySeed, ".gitmodules", "[submodule \"examples\"]\n\tpath = examples\n\turl = https://example.invalid/examples.git\n")
	badBashy := pinStack(t, bashySeed, "bad examples", map[string]string{"examples": "1111111111111111111111111111111111111111"})
	stackSeed := filepath.Join(home, "seed", filepath.FromSlash(stackSelector))
	if _, err := ygit.Init(ygit.InitOptions{Path: stackSeed}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, stackSeed, ".gitmodules", "[submodule \"bashy\"]\n\tpath = bashy\n\turl = "+filepath.ToSlash(bashySeed)+"\n")
	writeWork(t, stackSeed, "README.md", "stack\n")
	stack1 := pinStack(t, stackSeed, "stack one", map[string]string{"bashy": plain})
	stack2 := pinStack(t, stackSeed, "stack two", map[string]string{"bashy": badBashy})
	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, stackSelector); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(home, "src", filepath.FromSlash(stackSelector))
	if got := resolve(t, dest, "HEAD"); got != stack1 {
		t.Fatalf("stack HEAD = %s, want %s", got, stack1)
	}
	if _, err := src.Upgrade(home, stackSelector, badBashy); err == nil {
		t.Fatal("stack upgrade without the examples succeeded")
	}
	_ = stack2
	if got := resolve(t, dest, "HEAD"); got != stack1 {
		t.Fatalf("stack moved although the examples could not be had: %s", got)
	}
}

// Point 4 of ANSWER-972cc34b: a person's own change in examples/today when
// the new release moved it to bundled/today must NOT be told it lives in
// another repository.
func TestExamplesMoveBundledFolderNotReportedAsExternal(t *testing.T) {
	home, plain, first, _ := examplesFixture(t)
	bashySeed := filepath.Join(home, "seed", "bashy")
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: bashySeed, Branch: first}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, bashySeed, "bundled/today/today.bsh", "bundled today\n")
	withBundled := commitWork(t, bashySeed, "today moved to bundled")

	t.Setenv("BASHY_SRC_COMMIT", plain)
	if _, err := src.Fetch(home, "bashy"); err != nil {
		t.Fatal(err)
	}
	dir, err := src.ResolveCheckout(home, "bashy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ygit.Checkout(ygit.CheckoutOptions{RepoPath: dir, Branch: "local", Create: true}); err != nil {
		t.Fatal(err)
	}
	writeWork(t, dir, "examples/today/local.txt", "my today edit\n")
	commitWork(t, dir, "edit today")
	_, uerr := src.Upgrade(home, "bashy", withBundled)
	if uerr == nil {
		t.Fatal("expected refusal naming bundled/today")
	}
	msg := uerr.Error()
	if strings.Contains(msg, "now lives in its own repository") {
		t.Fatalf("bundled/today was falsely reported as living in another repo: %s", msg)
	}
	if !strings.Contains(msg, "examples/today -> bundled/today") {
		t.Fatalf("expected examples/today -> bundled/today in refusal, got: %s", msg)
	}
}
