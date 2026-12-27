package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoundThreeForms(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_OPTIONAL_LOCKS", "0")
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.invalid")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.invalid")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	root := t.TempDir()
	if _, err := Init(InitOptions{Path: root, InitialBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, root, map[string]string{".gitignore": "*.log\nout/\n", "d/a b": "old\n"}, "first")
	commitFiles(t, root, map[string]string{"d/a b": "new\n"}, "second")
	run := func(dir string, code int, want string, args ...string) {
		t.Helper()
		got, err := Exec(context.Background(), dir, args)
		if err != nil || got.ExitCode != code || got.Stdout != want {
			t.Fatalf("%v = %+v, %v, want (%q, %d)", args, got, err, want, code)
		}
	}
	oracle := func(dir string, code int, want string, args ...string) {
		t.Helper()
		if _, err := os.Stat("/usr/bin/git"); err != nil {
			return
		}
		cmd := exec.Command("/usr/bin/git", args...)
		cmd.Dir = dir
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || string(out) != want {
			t.Fatalf("system git %v = %q, %v, want (%q, %d)", args, out, err, want, code)
		}
	}
	repo, err := openRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	head, err := writeCommitTarget(repo, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	parent := head.ParentHashes[0].String()
	sub := filepath.Join(root, "d")
	run(sub, 0, "", "tag", "-a", "-m", "note", "v", "HEAD~1")
	for _, item := range []struct {
		dir, output string
		code        int
		args        []string
	}{
		{sub, "true\nfalse\nd/\n", 0, []string{"rev-parse", "--is-inside-work-tree", "--is-bare-repository", "--show-prefix"}},
		{root, "tag\n", 0, []string{"cat-file", "-t", "v"}},
		{root, "refs/heads/main commit\nrefs/tags/v tag\n", 0, []string{"for-each-ref", "--format=%(refname) %(objecttype)"}},
		{sub, ".gitignore:1:*.log\todd name.log\n", 0, []string{"check-ignore", "-v", "odd name.log"}},
		{root, "1\t0\n", 0, []string{"rev-list", "--left-right", "--count", "HEAD...HEAD~1"}},
	} {
		run(item.dir, item.code, item.output, item.args...)
		oracle(item.dir, item.code, item.output, item.args...)
	}
	write(t, sub, "scratch", "untracked\n")
	run(sub, 0, "? scratch\n", "status", "--porcelain=v2")
	oracle(sub, 0, "? scratch\n", "status", "--porcelain=v2")
	run(sub, 0, "? d/scratch\x00", "status", "--porcelain=v2", "-z")
	oracle(sub, 0, "? d/scratch\x00", "status", "--porcelain=v2", "-z")
	run(sub, 0, "", "update-ref", "refs/heads/new", "HEAD~1", strings.Repeat("0", 40))
	run(root, 128, "", "update-ref", "refs/heads/new", "HEAD", "HEAD")
	run(root, 128, "", "update-ref", "refs/heads/new", strings.Repeat("1", 40))
	run(root, 128, "", "update-ref", "refs/heads/new", "HEAD^{tree}")
	run(root, 0, parent+"\n", "rev-parse", "refs/heads/new")
	oracle(root, 0, parent+"\n", "rev-parse", "refs/heads/new")
	run(sub, 0, "", "update-ref", "refs/heads/new", "HEAD", "HEAD~1")
	oracle(root, 0, head.Hash.String()+"\n", "rev-parse", "refs/heads/new")
	write(t, sub, "a b", "work\n")
	run(sub, 0, "", "update-index", "--chmod=+x", "a b")
	run(sub, 0, "work\n", "show", ":d/a b")
	oracle(root, 0, "work\n", "show", ":d/a b")
	info, err := os.Stat(filepath.Join(sub, "a b"))
	if err != nil || info.Mode().Perm()&0o100 != 0 {
		t.Fatalf("chmod changed the working file: %v, %v", info, err)
	}
}

func TestRoundThreeStagedStash(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	if _, err := Init(InitOptions{Path: root, InitialBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	commitFiles(t, root, map[string]string{"staged": "base\n", "other": "base\n"}, "first")
	run := func(want string, args ...string) {
		t.Helper()
		res, err := Exec(context.Background(), root, args)
		if err != nil || res.ExitCode != 0 || res.Stdout != want {
			t.Fatalf("%v = %+v, %v, want %q", args, res, err, want)
		}
	}
	write(t, root, "staged", "index\n")
	run("", "add", "staged")
	write(t, root, "other", "unstaged\n")
	run("", "stash", "push", "-q", "--staged")
	run(" M other\n", "status", "--porcelain")
	run("stash@{0}\n", "stash", "list", "--format=%gd")
	run("index\n", "show", "refs/stash:staged")
	run("base\n", "show", "refs/stash:other")
	if got, err := os.ReadFile(filepath.Join(root, "staged")); err != nil || string(got) != "base\n" {
		t.Fatalf("working tree after staged stash: %q, %v", got, err)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"status", "--porcelain"}, " M other\n"},
			{[]string{"stash", "list", "--format=%gd"}, "stash@{0}\n"},
			{[]string{"show", "refs/stash:staged"}, "index\n"},
		} {
			cmd := exec.Command("/usr/bin/git", tc.args...)
			cmd.Dir = root
			if out, err := cmd.Output(); err != nil || string(out) != tc.want {
				t.Fatalf("system git %v = %q, %v, want %q", tc.args, out, err, tc.want)
			}
		}
	}
}
