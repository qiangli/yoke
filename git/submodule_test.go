package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gogit "github.com/go-git/go-git/v5"
)

// REV:PATH resolves the object at PATH, never REV itself (Sprint 227: the
// old answer for HEAD:<submodule> was HEAD's own commit).
func TestNativeRevParseRevPathResolvesThePath(t *testing.T) {
	dir := setupTestRepo(t)
	repo, err := gogit.PlainOpen(dir)
	if err != nil {
		t.Fatal(err)
	}
	head, _ := repo.Head()
	commit, _ := repo.CommitObject(head.Hash())
	tree, _ := commit.Tree()
	entry, err := tree.FindEntry("hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	res, err := nativeRevParse(context.Background(), dir, []string{"HEAD:hello.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(res.Stdout); got != entry.Hash.String() || got == head.Hash().String() {
		t.Fatalf("rev-parse HEAD:hello.txt = %q, want the blob %s (not HEAD %s)", got, entry.Hash, head.Hash())
	}
	res, err = nativeRevParse(context.Background(), dir, []string{"HEAD:missing"})
	if err != nil || res.ExitCode != 128 {
		t.Fatalf("missing path: res=%+v err=%v, want exit 128", res, err)
	}
}

func TestNativeSubmoduleServesOnlyUpdate(t *testing.T) {
	dir := setupTestRepo(t)
	for _, args := range [][]string{{"update", "--remote"}, {"sync"}, {"status", "--bogus"}, {}} {
		if _, err := nativeSubmodule(context.Background(), dir, args); !errors.Is(err, ErrUnsupported) {
			t.Errorf("submodule %q: err = %v, want ErrUnsupported", args, err)
		}
	}
	res, err := nativeSubmodule(context.Background(), dir, []string{"update", "--init", "--", "external/x"})
	if err != nil || res.ExitCode != 1 || !strings.Contains(res.Stderr, "did not match any submodule") {
		t.Fatalf("unknown path: res=%+v err=%v, want a pathspec error", res, err)
	}
}

// `submodule update --init --recursive` is the form a bootstrap script
// writes. It hydrates the submodules of each submodule too; without
// --recursive the nested one stays empty (todo b0f81504).
func TestNativeSubmoduleUpdateInitRecursive(t *testing.T) {
	needHostGit(t)
	base := t.TempDir()
	mk := func(name, file string) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, d, "init", "-q", "-b", "main")
		write(t, d, file, name+"\n")
		hostGit(t, d, "add", "-A")
		hostGit(t, d, "commit", "-q", "-m", "init")
		return d
	}
	addSub := func(parent, child, path string) {
		hostGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", child, path)
		hostGit(t, parent, "commit", "-q", "-m", "add "+path)
	}
	leaf := mk("leaf", "leaf.txt")
	mid := mk("mid", "mid.txt")
	addSub(mid, leaf, "inner")
	top := mk("top", "top.txt")
	addSub(top, mid, "outer")

	clone := func(name string) string {
		d := filepath.Join(base, name)
		hostGit(t, base, "clone", "-q", top, d)
		return d
	}
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }

	flat := clone("flat")
	res, err := nativeSubmodule(context.Background(), flat, []string{"update", "--init"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("update --init: res=%+v err=%v", res, err)
	}
	if !exists(filepath.Join(flat, "outer", "mid.txt")) {
		t.Fatal("update --init did not check out the submodule")
	}
	if exists(filepath.Join(flat, "outer", "inner", "leaf.txt")) {
		t.Fatal("update --init without --recursive checked out the nested submodule")
	}

	deep := clone("deep")
	res, err = nativeSubmodule(context.Background(), deep, []string{"update", "--init", "--recursive"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("update --init --recursive: res=%+v err=%v", res, err)
	}
	for _, p := range []string{"outer/mid.txt", "outer/inner/leaf.txt"} {
		if !exists(filepath.Join(deep, filepath.FromSlash(p))) {
			t.Errorf("update --init --recursive: %s is missing", p)
		}
	}
	if !strings.Contains(res.Stdout, "Submodule path 'outer': checked out") {
		t.Errorf("stdout = %q, want the checked-out line for outer", res.Stdout)
	}
}

// `submodule foreach` runs its command in each checked-out submodule with
// git's variables set, prints "Entering" unless --quiet, descends only with
// --recursive, and stops with 128 on a failing command (git-submodule(1)).
// The stand-in shell is /bin/sh; the embedder supplies the real one.
func TestNativeSubmoduleForeach(t *testing.T) {
	needHostGit(t)
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh on PATH")
	}
	old := SubmoduleShell
	t.Cleanup(func() { SubmoduleShell = old })

	SubmoduleShell = nil
	if _, err := nativeSubmodule(context.Background(), setupTestRepo(t), []string{"foreach", "true"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("foreach without a shell: err = %v, want ErrUnsupported", err)
	}
	SubmoduleShell = func(ctx context.Context, dir, script string, env []string) (string, string, int, error) {
		cmd := exec.CommandContext(ctx, "sh", "-c", script)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		var so, se strings.Builder
		cmd.Stdout, cmd.Stderr = &so, &se
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return so.String(), se.String(), ee.ExitCode(), nil
		}
		return so.String(), se.String(), 0, err
	}

	base := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, d, "init", "-q", "-b", "main")
		write(t, d, name+".txt", name+"\n")
		hostGit(t, d, "add", "-A")
		hostGit(t, d, "commit", "-q", "-m", "init")
		return d
	}
	addSub := func(parent, child, path string) {
		hostGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", child, path)
		hostGit(t, parent, "commit", "-q", "-m", "add "+path)
	}
	leaf, mid, top := mk("leaf"), mk("mid"), mk("top")
	addSub(mid, leaf, "inner")
	addSub(top, mid, "outer")
	work := filepath.Join(base, "work")
	hostGit(t, base, "clone", "-q", top, work)

	// Nothing checked out yet: every submodule is skipped.
	res, err := nativeSubmodule(context.Background(), work, []string{"foreach", "echo $name"})
	if err != nil || res.ExitCode != 0 || res.Stdout != "" {
		t.Fatalf("foreach before update: res=%+v err=%v, want no output", res, err)
	}
	if res, err := nativeSubmodule(context.Background(), work, []string{"update", "--init", "--recursive"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("update: res=%+v err=%v", res, err)
	}
	pin := strings.TrimSpace(hostGit(t, mid, "rev-parse", "HEAD"))

	res, err = nativeSubmodule(context.Background(), work, []string{"foreach", `echo "$name $sm_path $displaypath $sha1"; ls`})
	want := "Entering 'outer'\nouter outer outer " + pin + "\ninner\nmid.txt\n"
	if err != nil || res.ExitCode != 0 || res.Stdout != want {
		t.Fatalf("foreach: res=%+v err=%v, want stdout %q", res, err, want)
	}
	for _, args := range [][]string{{"foreach", "--quiet", "--recursive", "echo $displaypath"}, {"--quiet", "foreach", "--recursive", "echo $displaypath"}} {
		res, err = nativeSubmodule(context.Background(), work, args)
		if err != nil || res.ExitCode != 0 || res.Stdout != "outer\nouter/inner\n" {
			t.Fatalf("%v: res=%+v err=%v, want the two paths", args, res, err)
		}
	}
	res, err = nativeSubmodule(context.Background(), work, []string{"foreach", "--quiet", "--recursive", "exit 3"})
	if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "run_command returned non-zero status for outer") {
		t.Fatalf("failing command: res=%+v err=%v, want exit 128 naming outer", res, err)
	}
}

// describeFixture builds a history with the shapes the describe walk has to
// get right: an annotated tag behind a merge, a newer lightweight tag on the
// side branch, an exact annotated match, and a second annotated tag reached
// only through the merge.
//
//	c1 (annotated v1) - c2 - c3 ----------- m (merge) - c6 (annotated v2) - c7
//	                      \- s1 (light) - s2 (annotated side) -/
func describeFixture(t *testing.T) (dir string, rev map[string]string) {
	t.Helper()
	dir = t.TempDir()
	rev = map[string]string{}
	n := 0
	commit := func(name string) {
		n++
		write(t, dir, name+".txt", name+"\n")
		hostGit(t, dir, "add", "-A")
		cmd := exec.Command("git", "commit", "-q", "-m", name)
		cmd.Dir = dir
		date := "2024-01-0" + string(rune('0'+n)) + "T00:00:00+00:00"
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit %s: %v\n%s", name, err, out)
		}
		rev[name] = strings.TrimSpace(hostGit(t, dir, "rev-parse", "HEAD"))
	}
	hostGit(t, dir, "init", "-q", "-b", "main")
	commit("c1")
	hostGit(t, dir, "tag", "-a", "-m", "v1", "v1")
	commit("c2")
	hostGit(t, dir, "checkout", "-q", "-b", "side")
	commit("s1")
	hostGit(t, dir, "tag", "light")
	commit("s2")
	hostGit(t, dir, "tag", "-a", "-m", "side", "side-tag")
	hostGit(t, dir, "checkout", "-q", "main")
	commit("c3")
	hostGit(t, dir, "merge", "-q", "--no-ff", "-m", "m", "side")
	rev["m"] = strings.TrimSpace(hostGit(t, dir, "rev-parse", "HEAD"))
	commit("c6")
	hostGit(t, dir, "tag", "-a", "-m", "v2", "v2")
	commit("c7")
	return dir, rev
}

// `git describe` with no flag, --tags, --all and --always gives what host
// git gives, for every commit of the fixture and for a repository with no
// tag: the same name on success, the same message and status on failure.
func TestNativeDescribeMatchesHostGit(t *testing.T) {
	needHostGit(t)
	dir, rev := describeFixture(t)
	bare := t.TempDir()
	hostGit(t, bare, "init", "-q", "-b", "main")
	write(t, bare, "a.txt", "a\n")
	hostGit(t, bare, "add", "-A")
	hostGit(t, bare, "commit", "-q", "-m", "only")
	rev["bare"] = "HEAD"

	flagSets := [][]string{{}, {"--tags"}, {"--all"}, {"--always"}, {"--tags", "--always"}, {"--all", "--always"}}
	for _, name := range []string{"c1", "c2", "s1", "s2", "c3", "m", "c6", "c7", "bare"} {
		repo := dir
		if name == "bare" {
			repo = bare
		}
		for _, flags := range flagSets {
			args := append(append([]string{"describe"}, flags...), rev[name])
			t.Run(name+" "+strings.Join(flags, " "), func(t *testing.T) {
				wantOut, wantErr, wantCode := hostGitCode(t, repo, args...)
				got, err := Exec(context.Background(), repo, args)
				if err != nil {
					t.Fatalf("git %v: %v (host git: %q, exit %d)", args, err, wantOut, wantCode)
				}
				if got.Stdout != wantOut || got.ExitCode != wantCode || got.Stderr != wantErr {
					t.Fatalf("git %v = %+v\nhost git: stdout %q stderr %q exit %d", args, got, wantOut, wantErr, wantCode)
				}
			})
		}
	}
}

// `submodule status` prints what host git prints: a checked-out submodule
// with its describe, one whose checkout moved off the pin ("+"), with
// --cached, by path, nested with --recursive, and one never checked out
// ("-").
func TestNativeSubmoduleStatusMatchesHostGit(t *testing.T) {
	needHostGit(t)
	tagged, rev := describeFixture(t)
	base := t.TempDir()
	mk := func(name string) string {
		d := filepath.Join(base, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, d, "init", "-q", "-b", "main")
		write(t, d, name+".txt", name+"\n")
		hostGit(t, d, "add", "-A")
		hostGit(t, d, "commit", "-q", "-m", "init")
		return d
	}
	addSub := func(parent, child, path string) {
		hostGit(t, parent, "-c", "protocol.file.allow=always", "submodule", "add", "-q", child, path)
		hostGit(t, parent, "commit", "-q", "-m", "add "+path)
	}
	leaf, mid, top := mk("leaf"), mk("mid"), mk("top")
	addSub(mid, leaf, "inner")
	addSub(top, mid, "nested")
	addSub(top, tagged, "tagged")
	addSub(top, leaf, "plain")
	addSub(top, leaf, "unfetched")

	work := filepath.Join(base, "work")
	hostGit(t, base, "clone", "-q", top, work)
	hostGit(t, work, "-c", "protocol.file.allow=always", "submodule", "update", "-q", "--init", "--recursive", "nested", "tagged", "plain")

	check := func(args ...string) {
		t.Helper()
		args = append([]string{"submodule"}, args...)
		wantOut, wantErr, wantCode := hostGitCode(t, work, args...)
		got, err := Exec(context.Background(), work, args)
		if err != nil {
			t.Fatalf("git %v: %v (host git: %q)", args, err, wantOut)
		}
		if got.Stdout != wantOut || got.ExitCode != wantCode || got.Stderr != wantErr {
			t.Fatalf("git %v = %+v\nhost git: stdout %q stderr %q exit %d", args, got, wantOut, wantErr, wantCode)
		}
	}
	check("status")
	check("status", "--recursive")
	check("status", "tagged")
	check("--quiet", "status")
	// Move one checkout off its pin, to each shape of the tagged history.
	for _, name := range []string{"c2", "s1", "m", "c6"} {
		hostGit(t, filepath.Join(work, "tagged"), "checkout", "-q", rev[name])
		check("status")
		check("status", "--cached")
	}
}
