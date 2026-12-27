package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeWriteForms(t *testing.T) {
	setenv := map[string]string{
		"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t",
		"GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t",
		"GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
		"GIT_CONFIG_GLOBAL": os.DevNull,
	}
	for key, value := range setenv {
		t.Setenv(key, value)
	}
	run := func(t *testing.T, dir string, args ...string) *ExecResult {
		t.Helper()
		res, err := Exec(context.Background(), dir, args)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return res
	}
	setup := func(t *testing.T) string {
		t.Helper()
		root := t.TempDir()
		if _, err := Init(InitOptions{Path: root, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, root, map[string]string{"a": "first\n", "d/sp ace-é": "base\n", "b": "base\n"}, "first")
		commitFiles(t, root, map[string]string{"a": "second\n"}, "second")
		if res := run(t, root, "branch", "side"); res.ExitCode != 0 {
			t.Fatal(res.Stderr)
		}
		write(t, root, "d/sp ace-é", "staged\n")
		write(t, root, "b", "staged\n")
		if res := run(t, root, "add", "--", "d/sp ace-é", "b"); res.ExitCode != 0 {
			t.Fatal(res.Stderr)
		}
		write(t, root, "d/sp ace-é", "work\n")
		write(t, root, "a", "work\n")
		write(t, root, "d/untracked", "keep\n")
		return root
	}
	const path = "d/sp ace-é"
	for _, tc := range []struct {
		label string
		sub   string
		args  []string
		code  int
		out   string
		file  string // expected contents at path, or empty after mv
		stage string
	}{
		{"checkout implicit path", "d", []string{"checkout", "sp ace-é"}, 0, "", "staged\n", "staged\n"},
		{"checkout implicit revision and path", "d", []string{"checkout", "HEAD", "sp ace-é"}, 0, "", "base\n", "base\n"},
		{"restore excludes relative path", "d", []string{"restore", ":!sp ace-é", "."}, 0, "", "work\n", "staged\n"},
		{"reset absent path without separator", "d", []string{"reset", "missing"}, 128, "", "work\n", "staged\n"},
		{"dry add", "d", []string{"add", "-n", "."}, 0, "add 'd/sp ace-é'\nadd 'd/untracked'\n", "work\n", "staged\n"},
		{"update index adds file", "d", []string{"update-index", "--add", "untracked"}, 0, "", "work\n", "staged\n"},
		{"commit includes other staged paths", "d", []string{"commit", "-qim", "included", "sp ace-é"}, 0, "", "work\n", "work\n"},

		{"restore both", "d", []string{"restore", "-qSWsHEAD", "--", "."}, 0, "", "base\n", "base\n"},
		{"restore stage only", "d", []string{"restore", "-S", "--source", "HEAD", "."}, 0, "", "work\n", "base\n"},
		{"restore index", "d", []string{"restore", "--worktree", "."}, 0, "", "staged\n", "staged\n"},
		{"checkout folder", "", []string{"checkout", "-q", "HEAD", "--", "d"}, 0, "", "base\n", "base\n"},
		{"checkout index", "d", []string{"checkout", "--", "."}, 0, "", "staged\n", "staged\n"},
		{"refuse before writing", "", []string{"restore", "--", path, "missing"}, 1, "", "work\n", "staged\n"},
		{"add missing operand", "d", []string{"add", "sp ace-é", "missing"}, 128, "", "work\n", "staged\n"},
		{"add tracked only", "d", []string{"add", "-u", "."}, 0, "", "work\n", "work\n"},
		{"refuse tree as hard reset target", "", []string{"reset", "--hard", "HEAD^{tree}"}, 128, "", "work\n", "staged\n"},
		{"reset relative", "d", []string{"reset", "-q", "HEAD", "sp ace-é"}, 0, "", "work\n", "base\n"},
		{"reset output", "", []string{"reset", "--", "b"}, 0, "Unstaged changes after reset:\nM\ta\nM\tb\nM\td/sp ace-é\n", "work\n", "staged\n"},
		{"switch output", "", []string{"switch", "side"}, 0, "M\ta\nM\tb\nM\t\"d/sp ace-\\303\\251\"\n", "work\n", "staged\n"},
		{"missing branch", "", []string{"switch", "missing"}, 128, "", "work\n", "staged\n"},
		{"stash selection", "d", []string{"stash", "push", "-q", "-m", "selected", "--", "."}, 0, "", "base\n", "base\n"},
		{"mv staged and dirty", "d", []string{"mv", "sp ace-é", "renamed"}, 0, "", "", ""},
		{"mv skip existing", "d", []string{"mv", "-k", "sp ace-é", "untracked"}, 0, "", "work\n", "staged\n"},
		{"commit only", "d", []string{"commit", "-qom", "selected", "--", "sp ace-é"}, 0, "", "work\n", "work\n"},
		{"refresh dirty", "", []string{"update-index", "--refresh"}, 1, "a: needs update\nd/sp ace-é: needs update\n", "work\n", "staged\n"},
		{"refresh quiet", "", []string{"update-index", "-q", "--refresh"}, 0, "", "work\n", "staged\n"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			root := setup(t)
			dir := filepath.Join(root, tc.sub)
			res := run(t, dir, tc.args...)
			if res.ExitCode != tc.code || res.Stdout != tc.out {
				t.Fatalf("result %+v, want status %d and stdout %q", res, tc.code, tc.out)
			}
			got, err := os.ReadFile(filepath.Join(root, path))
			if string(got) != tc.file || err != nil && (tc.file != "" || !os.IsNotExist(err)) {
				t.Errorf("worktree %q, %v, want %q", got, err, tc.file)
			}
			repo, err := openRepo(root)
			if err != nil {
				t.Fatal(err)
			}
			idx, err := repo.Storer.Index()
			if err != nil {
				t.Fatal(err)
			}
			entry, err := idx.Entry(path)
			if tc.stage != "" {
				if err != nil {
					t.Fatal(err)
				}
				data, err := blobBytes(repo, entry.Hash)
				if err != nil || string(data) != tc.stage {
					t.Errorf("index %q, %v, want %q", data, err, tc.stage)
				}
			} else if err == nil {
				t.Errorf("old path still staged: %+v", entry)
			}
			if readFile(t, root, "d/untracked") != "keep\n" {
				t.Fatal("untracked file changed")
			}
			tree := run(t, root, "write-tree")
			if tree.ExitCode != 0 || len(strings.TrimSpace(tree.Stdout)) != 40 {
				t.Fatalf("write-tree: %+v", tree)
			}
			if _, err := os.Stat("/usr/bin/git"); err != nil {
				return
			}
			hostRoot := setup(t)
			out, stderr, code := hostGitCode(t, filepath.Join(hostRoot, tc.sub), tc.args...)
			if out != res.Stdout || code != res.ExitCode {
				t.Fatalf("system git: status %d, stdout %q, stderr %q", code, out, stderr)
			}
			for _, args := range [][]string{
				{"write-tree"}, {"status", "--short"}, {"symbolic-ref", "HEAD"},
				{"rev-parse", "HEAD^{tree}"},
			} {
				if got, _, code := hostGitCode(t, root, args...); code != 0 {
					t.Errorf("inspect native repository with %v: exit %d", args, code)
				} else if want, _, _ := hostGitCode(t, hostRoot, args...); got != want {
					t.Errorf("%v: native %q, system %q", args, got, want)
				} else if args[0] == "write-tree" && got != tree.Stdout {
					t.Errorf("native write-tree: %q, want %q", tree.Stdout, got)
				}
			}
			if tc.args[0] == "stash" {
				for _, rev := range []string{"refs/stash", "refs/stash^{tree}", "refs/stash^2^{tree}"} {
					got, _, code := hostGitCode(t, root, "rev-parse", "--verify", rev)
					want, _, _ := hostGitCode(t, hostRoot, "rev-parse", "--verify", rev)
					if code != 0 || got != want {
						t.Errorf("%s: native %q (exit %d), system %q", rev, got, code, want)
					}
				}
			}
		})
	}
}

func TestNativeWriteFormsLinkedWorktree(t *testing.T) {
	root := makeTwoCommitRepo(t)
	setLocalIdentity(t, root)
	run := func(dir string, args ...string) string {
		t.Helper()
		result, err := Exec(t.Context(), dir, args)
		if err != nil || result.ExitCode != 0 {
			t.Fatalf("%v: %+v, %v", args, result, err)
		}
		return result.Stdout
	}
	topic := filepath.Join(t.TempDir(), "topic")
	run(root, "worktree", "add", "-b", "topic", topic)
	if _, err := ConfigSet(root, "core.autocrlf", "true", false, false); err != nil {
		t.Fatal(err)
	}
	write(t, topic, "d/script", "original\r\n")
	write(t, topic, ".gitignore", "*.local\n")
	if err := os.Chmod(filepath.Join(topic, "d/script"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("script", filepath.Join(topic, "d/link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	run(topic, "add", "-A")
	run(topic, "commit", "-qm", "add script and link")
	sub := filepath.Join(topic, "d")
	write(t, sub, "notes.local", "untracked\n")
	remove(t, sub, "link")
	symlinkTo(t, "notes.local", filepath.Join(sub, "link"))
	write(t, sub, "script", "modified\n")
	if err := os.Chmod(filepath.Join(sub, "script"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(sub, "restore", "-W", "--", ".")
	if target, err := os.Readlink(filepath.Join(sub, "link")); err != nil || target != "script" {
		t.Fatalf("link = %q, %v", target, err)
	}
	if got := readFile(t, sub, "script"); got != "original\r\n" {
		t.Errorf("script = %q, want CRLF checkout", got)
	}
	mode, err := os.Stat(filepath.Join(sub, "script"))
	if err != nil || mode.Mode()&0o100 == 0 {
		t.Fatalf("restored script lost its executable bit: %v, %v", mode, err)
	}
	if got := readFile(t, sub, "notes.local"); got != "untracked\n" {
		t.Errorf("ignored file changed to %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "d")); !os.IsNotExist(err) {
		t.Fatalf("linked index change affected the main worktree: %v", err)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		if out, stderr, code := hostGitCode(t, topic, "status", "--short"); code != 0 || out != "" {
			t.Errorf("host sees a dirty linked worktree: %q, %q, exit %d", out, stderr, code)
		}
		if got, _, _ := hostGitCode(t, sub, "write-tree"); got != run(sub, "write-tree") {
			t.Errorf("linked write-tree disagrees with host: %q", got)
		}
	}
}

func TestNativeStashUntrackedRoundTrip(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	setup := func() string {
		root := t.TempDir()
		if _, err := Init(InitOptions{Path: root, InitialBranch: "main"}); err != nil {
			t.Fatal(err)
		}
		commitFiles(t, root, map[string]string{"d/tracked": "base\n", ".gitignore": "*.log\n"}, "base")
		write(t, root, "d/tracked", "local\n")
		write(t, root, "d/é new", "untracked\n")
		write(t, root, "d/ignore.log", "ignored\n")
		return root
	}
	root := setup()
	host := ""
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		host = setup()
	}
	run := func(args ...string) *ExecResult {
		t.Helper()
		got, err := Exec(t.Context(), filepath.Join(root, "d"), args)
		if err != nil || got.ExitCode != 0 {
			t.Fatalf("%v: %+v, %v", args, got, err)
		}
		if host != "" {
			out, stderr, code := hostGitCode(t, filepath.Join(host, "d"), args...)
			if got.Stdout != out || got.ExitCode != code {
				t.Fatalf("%v: native %q; system %q, %q (exit %d)", args, got.Stdout, out, stderr, code)
			}
		}
		return got
	}
	run("stash", "push", "-q", "-u")
	if got := readFile(t, root, "d/tracked"); got != "base\n" {
		t.Fatalf("tracked file after push: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "d", "é new")); !os.IsNotExist(err) {
		t.Fatalf("untracked file still present: %v", err)
	}
	if out := run("stash", "list").Stdout; !strings.HasSuffix(out, " base\n") {
		t.Fatalf("stash list: %q", out)
	}
	run("rev-parse", "refs/stash")
	run("stash", "pop", "-q")
	for name, want := range map[string]string{"d/tracked": "local\n", "d/é new": "untracked\n", "d/ignore.log": "ignored\n"} {
		if got := readFile(t, root, name); got != want {
			t.Errorf("%s after pop: %q, want %q", name, got, want)
		}
	}
	if out := run("stash", "list").Stdout; out != "" {
		t.Fatalf("stash list after pop: %q", out)
	}
}

func TestPreservingResetRestoresMissingTrackedPath(t *testing.T) {
	for _, mode := range []string{"--keep", "--merge"} {
		t.Run(mode, func(t *testing.T) {
			setup := func() string {
				dir := t.TempDir()
				mustExec(t, dir, "init")
				commitFiles(t, dir, map[string]string{"a.txt": "old\n", "other.txt": "base\n"}, "first")
				commitFiles(t, dir, map[string]string{"a.txt": "new\n"}, "second")
				if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
					t.Fatal(err)
				}
				write(t, dir, "other.txt", "keep this edit\n")
				return dir
			}
			dir := setup()
			args := []string{"reset", "-q", mode, "HEAD~1"}
			got := mustExec(t, dir, args...)
			want := " M other.txt\n"
			if readA(t, dir) != "old\n" || mustExec(t, dir, "status", "--porcelain").Stdout != want {
				t.Fatal("reset failed to restore the missing file and preserve the edit")
			}
			if _, err := os.Stat("/usr/bin/git"); err == nil {
				host := setup()
				out, _, code := hostGitCode(t, host, args...)
				if code != 0 || out != got.Stdout || readA(t, host) != readA(t, dir) || hostGit(t, host, "status", "--porcelain") != want {
					t.Fatalf("host %v exit %d stdout %q", args, code, out)
				}
			}
		})
	}
}

func TestCommitIncludeStagesOnlyIndexedPaths(t *testing.T) {
	setup := func() string {
		dir := makeTwoCommitRepo(t)
		write(t, dir, "a.txt", "edited\n")
		write(t, dir, "new.txt", "untracked\n")
		return dir
	}
	dir := setup()
	bad := []string{"commit", "-q", "-i", "new.txt", "-m", "include"}
	good := []string{"commit", "-q", "-i", ".", "-m", "include"}
	head := checkoutRev(t, dir, "HEAD")
	res, err := Exec(t.Context(), dir, bad)
	if err != nil || res.ExitCode != 128 || checkoutRev(t, dir, "HEAD") != head {
		t.Fatalf("include on an untracked file: %+v, %v", res, err)
	}
	mustExec(t, dir, good...)
	want := "?? new.txt\n"
	if got := mustExec(t, dir, "status", "--porcelain").Stdout; got != want {
		t.Fatalf("status = %q, want %q", got, want)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		host := setup()
		if _, _, code := hostGitCode(t, host, bad...); code != res.ExitCode {
			t.Fatalf("host commit exit = %d, native = %d", code, res.ExitCode)
		}
		hostGit(t, host, good...)
		if st := hostGit(t, host, "status", "--porcelain"); st != want {
			t.Fatalf("host status = %q, want %q", st, want)
		}
	}
}

func TestStashStagedAdditionMissingFromWorktree(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "T", "GIT_AUTHOR_EMAIL": "t@example.invalid",
		"GIT_COMMITTER_NAME": "T", "GIT_COMMITTER_EMAIL": "t@example.invalid",
		"GIT_AUTHOR_DATE": "2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE": "2026-01-01T00:00:00Z",
	})
	stage := func(dir string) {
		write(t, dir, "new.txt", "staged\n")
		mustExec(t, dir, "add", "new.txt")
		if err := os.Remove(filepath.Join(dir, "new.txt")); err != nil {
			t.Fatal(err)
		}
	}
	stage(dir)
	mustExec(t, dir, "stash", "push", "-q")
	stash := checkoutRev(t, dir, "refs/stash")
	if got := mustExec(t, dir, "show", "refs/stash:new.txt").Stdout; got != "staged\n" {
		t.Fatalf("stashed addition = %q", got)
	}
	stage(dir)
	mustExec(t, dir, "stash", "push", "-q")
	if checkoutRev(t, dir, "refs/stash") != stash || strings.Count(mustExec(t, dir, "stash", "list").Stdout, "\n") != 1 {
		t.Fatal("identical stash added a second reflog entry")
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		stage(dir)
		if out, err := plainGit(t, dir, "stash", "push", "-q"); err != nil {
			t.Fatalf("host stash: %v\n%s", err, out)
		}
		if got := checkoutRev(t, dir, "refs/stash"); got != stash || strings.Count(hostGit(t, dir, "stash", "list"), "\n") != 1 {
			t.Fatalf("host stash = %s, want %s with one reflog entry", got, stash)
		}
	}
}

func TestStashKeepIndexWithEmptyIndex(t *testing.T) {
	setup := func() string {
		dir := makeTwoCommitRepo(t)
		mustExec(t, dir, "rm", "-q", "a.txt")
		return dir
	}
	dir := setup()
	args := []string{"stash", "push", "-q", "--keep-index"}
	mustExec(t, dir, args...)
	if readA(t, dir) != secondContent || mustExec(t, dir, "status", "--porcelain").Stdout != "" {
		t.Fatal("stash failed to restore HEAD after saving an empty index")
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		host := setup()
		hostGit(t, host, args...)
		if readA(t, host) != readA(t, dir) || hostGit(t, host, "status", "--porcelain") != "" {
			t.Fatal("host stash produced a different checkout")
		}
	}
}

func TestPreservingResetRefusesSymlinkRemoval(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	link := filepath.Join(dir, "link")
	if err := os.Symlink("a.txt", link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	mustExec(t, dir, "add", "link")
	mustExec(t, dir, "commit", "-q", "-m", "link")
	head := checkoutRev(t, dir, "HEAD")
	stages := mustExec(t, dir, "ls-files", "-s").Stdout
	for _, mode := range []string{"--keep", "--merge"} {
		if _, err := Exec(t.Context(), dir, []string{"reset", mode, "HEAD~1"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("reset %s: %v, want ErrUnsupported", mode, err)
		}
		if target, err := os.Readlink(link); err != nil || target != "a.txt" || checkoutRev(t, dir, "HEAD") != head ||
			mustExec(t, dir, "ls-files", "-s").Stdout != stages {
			t.Fatalf("reset %s changed the worktree, index, or HEAD", mode)
		}
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		hostGit(t, dir, "update-index", "--refresh")
		hostGit(t, dir, "reset", "--keep", "HEAD~1")
		if _, err := os.Lstat(link); !os.IsNotExist(err) {
			t.Fatalf("host reset left symlink: %v", err)
		}
	}
}

func TestStashPopCarriesAnExistingDeletion(t *testing.T) {
	setup := func() string {
		dir := makeTwoCommitRepo(t)
		setLocalIdentity(t, dir)
		commitFiles(t, dir, map[string]string{"b.txt": "base\n"}, "add b")
		if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "b.txt", "stashed\n")
		mustExec(t, dir, "stash", "push", "-q")
		if err := os.Remove(filepath.Join(dir, "a.txt")); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := setup()
	args := []string{"stash", "pop", "-q"}
	mustExec(t, dir, args...)
	want := " D a.txt\n M b.txt\n"
	if st := mustExec(t, dir, "status", "--porcelain").Stdout; st != want {
		t.Fatalf("status after pop = %q, want %q", st, want)
	}
	if _, err := os.Stat("/usr/bin/git"); err == nil {
		host := setup()
		hostGit(t, host, args...)
		if st := hostGit(t, host, "status", "--porcelain"); st != want {
			t.Fatalf("host status = %q, want %q", st, want)
		}
	}
}
