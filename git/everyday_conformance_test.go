package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEverydayDiffRenamesConfig(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	tenLines := func(prefix string) string {
		var s string
		for i := 0; i < 10; i++ {
			s += prefix + " line " + string(rune('0'+i)) + "\n"
		}
		return s
	}
	write(t, dir, "in_place/note.txt", tenLines("keep"))
	write(t, dir, "old_dir/exact.txt", tenLines("exact"))
	write(t, dir, "old_dir/edited.txt", tenLines("edited"))
	write(t, dir, "shared/source.txt", tenLines("shared"))
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-q", "-m", "base")

	write(t, dir, "in_place/note.txt", "changed first\n"+tenLines("keep")[len("keep line 0\n"):])
	if err := os.RemoveAll(filepath.Join(dir, "old_dir")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "new_dir/exact.txt", tenLines("exact"))
	write(t, dir, "new_dir/edited.txt", "edited top\n"+tenLines("edited")[len("edited line 0\n"):])
	write(t, dir, "shared/source.txt", tenLines("shared")+"extra\n")
	write(t, dir, "copied/target.txt", tenLines("shared"))
	hostGit(t, dir, "add", "-A")
	hostGit(t, dir, "commit", "-q", "-m", "second")

	compare := func(args ...string) {
		t.Helper()
		res, err := Exec(context.Background(), dir, args)
		if err != nil {
			t.Fatalf("Exec(%v): unexpected err=%v", args, err)
		}
		wantOut, wantErr, wantCode := hostGitCode(t, dir, args...)
		if res.ExitCode != wantCode || res.Stdout != wantOut || res.Stderr != wantErr {
			t.Fatalf("Exec(%v):\ngot  code=%d stdout=%q stderr=%q\nwant code=%d stdout=%q stderr=%q",
				args, res.ExitCode, res.Stdout, res.Stderr, wantCode, wantOut, wantErr)
		}
	}

	hostGit(t, dir, "config", "diff.renames", "false")
	compare("diff", "--numstat", "HEAD^..HEAD")
	compare("diff", "--stat", "HEAD^..HEAD")
	compare("diff", "--name-status", "HEAD^..HEAD")
	compare("diff", "HEAD^..HEAD")
	compare("diff", "--numstat", "-M", "HEAD^..HEAD")
	compare("diff", "--numstat", "--find-renames", "HEAD^..HEAD")
	compare("-c", "diff.renames=true", "diff", "--numstat", "HEAD^..HEAD")

	if _, err := Exec(context.Background(), dir, []string{"diff", "--numstat", "-C", "-C", "HEAD^..HEAD"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff -C -C: got err=%v, want ErrUnsupported", err)
	}

	// diff.renames=copies requires copy detection unless overridden by --no-renames or -M.
	if _, err := Exec(context.Background(), dir, []string{"-c", "diff.renames=copies", "diff", "--numstat", "HEAD^..HEAD"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff.renames=copies: got err=%v, want ErrUnsupported", err)
	}
	compare("-c", "diff.renames=copies", "diff", "--numstat", "--no-renames", "HEAD^..HEAD")
	compare("-c", "diff.renames=copies", "diff", "--numstat", "-M", "HEAD^..HEAD")
	compare("-c", "diff.renames=invalid", "diff", "--numstat", "HEAD^..HEAD")
}

func TestEverydayPushTrackingAndMatchingRefusal(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	makePair := func(t *testing.T) (parent, child, initB1 string) {
		t.Helper()
		parent = t.TempDir()
		hostGit(t, parent, "init", "-q", "-b", "main")
		write(t, parent, "item.txt", "base\n")
		hostGit(t, parent, "add", "item.txt")
		hostGit(t, parent, "commit", "-q", "-m", "init")
		hostGit(t, parent, "branch", "b1")
		hostGit(t, parent, "branch", "b2")
		child = filepath.Join(t.TempDir(), "child")
		hostGit(t, parent, "clone", "-q", parent, child)

		// Advance b1 and b2 in parent, leaving parent checked out on b2.
		hostGit(t, parent, "checkout", "-q", "b1")
		write(t, parent, "item.txt", "parent-b1\n")
		hostGit(t, parent, "commit", "-q", "-a", "-m", "parent-b1")
		hostGit(t, parent, "checkout", "-q", "b2")
		write(t, parent, "item.txt", "parent-b2\n")
		hostGit(t, parent, "commit", "-q", "-a", "-m", "parent-b2")

		// Prepare diverging b1 and fast-forward main in child.
		initB1 = hostGit(t, child, "rev-parse", "origin/b1")
		hostGit(t, child, "checkout", "-q", "-b", "b1", "origin/b1")
		write(t, child, "item.txt", "child-b1\n")
		hostGit(t, child, "commit", "-q", "-a", "-m", "child-b1")
		hostGit(t, child, "checkout", "-q", "main")
		write(t, child, "item.txt", "child-main\n")
		hostGit(t, child, "commit", "-q", "-a", "-m", "child-main")
		return parent, child, initB1
	}

	_, nativeChild, initB1 := makePair(t)
	initMain := hostGit(t, nativeChild, "rev-parse", "origin/main")

	// Matching refspecs ":" and "+:" must refuse cleanly via both Push and Exec without mutating refs.
	for _, spec := range []string{":", "+:"} {
		if _, err := Push(PushOptions{RepoPath: nativeChild, Remote: "origin", Branch: spec}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Push(%q): got err=%v, want ErrUnsupported", spec, err)
		}
		if _, err := Exec(context.Background(), nativeChild, []string{"push", "origin", spec}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("Exec(push origin %q): got err=%v, want ErrUnsupported", spec, err)
		}
	}
	if got := hostGit(t, nativeChild, "rev-parse", "origin/main"); got != initMain {
		t.Fatalf("refused matching push changed origin/main: got %q want %q", got, initMain)
	}

	// Compare tracking branch updates against real git on individual pushes and deletion.
	_, hostChild, _ := makePair(t)
	if res, err := Exec(context.Background(), nativeChild, []string{"push", "origin", "main"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("native push main: res=%+v err=%v", res, err)
	}
	hostGit(t, hostChild, "push", "-q", "origin", "main")
	if got, want := hostGit(t, nativeChild, "rev-parse", "origin/main"), hostGit(t, nativeChild, "rev-parse", "main"); got != want {
		t.Fatalf("native origin/main not updated: got %q want %q", got, want)
	}
	if got, want := hostGit(t, hostChild, "rev-parse", "origin/main"), hostGit(t, hostChild, "rev-parse", "main"); got != want {
		t.Fatalf("host origin/main mismatch: got %q want %q", got, want)
	}

	// Failed non-fast-forward push leaves origin/b1 untouched, matching real git.
	res, err := Exec(context.Background(), nativeChild, []string{"push", "origin", "b1"})
	if err != nil || res.ExitCode == 0 {
		t.Fatalf("non-ff push b1 unexpectedly succeeded: res=%+v err=%v", res, err)
	}
	if _, _, code := hostGitCode(t, hostChild, "push", "origin", "b1"); code == 0 {
		t.Fatalf("host non-ff push b1 unexpectedly succeeded")
	}
	if got := hostGit(t, nativeChild, "rev-parse", "origin/b1"); got != initB1 {
		t.Fatalf("failed push updated origin/b1: got %q want %q", got, initB1)
	}

	// Deleting remote branch removes local tracking ref origin/b1, matching real git.
	if res, err := Exec(context.Background(), nativeChild, []string{"push", "origin", ":b1"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("native delete push :b1: res=%+v err=%v", res, err)
	}
	hostGit(t, hostChild, "push", "-q", "origin", ":b1")
	_, _, nativeTrackCode := hostGitCode(t, nativeChild, "show-ref", "--verify", "refs/remotes/origin/b1")
	_, _, hostTrackCode := hostGitCode(t, hostChild, "show-ref", "--verify", "refs/remotes/origin/b1")
	if nativeTrackCode == 0 || nativeTrackCode != hostTrackCode {
		t.Fatalf("tracking ref after :b1 delete: native code=%d host code=%d", nativeTrackCode, hostTrackCode)
	}
}

func TestEverydayPrePushHookToURL(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	setupScenario := func(t *testing.T) (work string) {
		t.Helper()
		work = t.TempDir()
		hostGit(t, work, "init", "-q", "-b", "main")
		hostGit(t, work, "config", "push.default", "upstream")
		hostGit(t, work, "init", "-q", "--bare", filepath.Join(work, "target.git"))
		hostGit(t, work, "remote", "add", "up", "target.git")
		write(t, work, "f.txt", "one\n")
		hostGit(t, work, "add", "f.txt")
		hostGit(t, work, "commit", "-q", "-m", "one")
		hostGit(t, work, "push", "-q", "up", "HEAD:remote-branch")
		hostGit(t, work, "checkout", "-q", "-b", "topic", "up/remote-branch")
		write(t, work, "f.txt", "two\n")
		hostGit(t, work, "add", "f.txt")
		hostGit(t, work, "commit", "-q", "-m", "two")
		hook := "#!/bin/sh\nprintf '%s\\n%s\\n' \"$1\" \"$2\" >recorded\ncat >>recorded\n"
		if err := os.WriteFile(filepath.Join(work, ".git", "hooks", "pre-push"), []byte(hook), 0o755); err != nil {
			t.Fatal(err)
		}
		return work
	}

	// 1. Compare Push(..., Remote: "target.git", Branch: "HEAD", RunHooks: true) and Exec against real git.
	hostWork := setupScenario(t)
	hostGit(t, hostWork, "push", "-q", "target.git", "HEAD")
	wantURLHook, err := os.ReadFile(filepath.Join(hostWork, "recorded"))
	if err != nil {
		t.Fatal(err)
	}

	pushWork := setupScenario(t)
	if _, err := Push(PushOptions{RepoPath: pushWork, Remote: "target.git", Branch: "HEAD", RunHooks: true}); err != nil {
		t.Fatalf("Push(target.git, HEAD): %v", err)
	}
	gotPushHook, err := os.ReadFile(filepath.Join(pushWork, "recorded"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotPushHook) != string(wantURLHook) {
		t.Fatalf("Push pre-push hook input mismatch:\ngot:\n%s\nwant:\n%s", gotPushHook, wantURLHook)
	}

	execWork := setupScenario(t)
	if res, err := Exec(context.Background(), execWork, []string{"push", "target.git", "HEAD"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec(push target.git HEAD): res=%+v err=%v", res, err)
	}
	gotExecHook, err := os.ReadFile(filepath.Join(execWork, "recorded"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotExecHook) != string(wantURLHook) {
		t.Fatalf("Exec pre-push hook input mismatch:\ngot:\n%s\nwant:\n%s", gotExecHook, wantURLHook)
	}

	// 2. Default `git push` under push.default=upstream pushes topic -> remote-branch on configured remote `up`.
	hostDefault := setupScenario(t)
	hostGit(t, hostDefault, "push", "-q")
	wantDefaultHook, err := os.ReadFile(filepath.Join(hostDefault, "recorded"))
	if err != nil {
		t.Fatal(err)
	}

	pushDefault := setupScenario(t)
	if _, err := Push(PushOptions{RepoPath: pushDefault, RunHooks: true}); err != nil {
		t.Fatalf("Push(default upstream): %v", err)
	}
	gotDefaultPush, err := os.ReadFile(filepath.Join(pushDefault, "recorded"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDefaultPush) != string(wantDefaultHook) {
		t.Fatalf("Push(default upstream) hook mismatch:\ngot:\n%s\nwant:\n%s", gotDefaultPush, wantDefaultHook)
	}

	execDefault := setupScenario(t)
	if res, err := Exec(context.Background(), execDefault, []string{"push"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec(push default upstream): res=%+v err=%v", res, err)
	}
	gotDefaultExec, err := os.ReadFile(filepath.Join(execDefault, "recorded"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotDefaultExec) != string(wantDefaultHook) {
		t.Fatalf("Exec(push default upstream) hook mismatch:\ngot:\n%s\nwant:\n%s", gotDefaultExec, wantDefaultHook)
	}
}

func TestEverydayPushQuarantineHookRefusal(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	makeDestAndSrc := func(t *testing.T) (src, dest string) {
		t.Helper()
		src = t.TempDir()
		hostGit(t, src, "init", "-q", "-b", "main")
		dest = filepath.Join(src, "dest.git")
		hostGit(t, src, "init", "-q", "--bare", dest)
		preReceive := "#!/bin/sh\nwhile read old new ref; do\n\ttest \"$(git log -1 --format=%s \"$new\")\" = blocked && exit 1\ndone\nexit 0\n"
		if err := os.WriteFile(filepath.Join(dest, "hooks", "pre-receive"), []byte(preReceive), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, src, "ok.txt", "accepted\n")
		hostGit(t, src, "add", "ok.txt")
		hostGit(t, src, "commit", "-q", "-m", "allowed")
		return src, dest
	}

	// Native Push and Exec must refuse cleanly with ErrUnsupported before running client pre-push or writing objects.
	src, _ := makeDestAndSrc(t)
	prePushMarker := filepath.Join(src, "pre-push-ran")
	prePush := "#!/bin/sh\ntouch pre-push-ran\nexit 0\n"
	if err := os.WriteFile(filepath.Join(src, ".git", "hooks", "pre-push"), []byte(prePush), 0o755); err != nil {
		t.Fatal(err)
	}
	okCommit := strings.TrimSpace(hostGit(t, src, "rev-parse", "HEAD"))

	if _, err := Push(PushOptions{RepoPath: src, Remote: "dest.git", Branch: "HEAD", RunHooks: true}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Push to repo with pre-receive hook: got err=%v, want ErrUnsupported", err)
	}
	if _, err := Exec(context.Background(), src, []string{"push", "dest.git", "HEAD"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Exec push to repo with pre-receive hook: got err=%v, want ErrUnsupported", err)
	}
	if _, err := os.Stat(prePushMarker); !os.IsNotExist(err) {
		t.Fatalf("client pre-push hook ran before destination pre-receive refusal")
	}
	if _, _, code := hostGitCode(t, src, "--git-dir=dest.git", "cat-file", "-e", okCommit); code == 0 {
		t.Fatalf("destination repo received objects despite refusal")
	}

	// Real git runs pre-receive under quarantine: accepts "allowed", rejects "blocked" without installing objects.
	hostSrc, _ := makeDestAndSrc(t)
	allowedOID := strings.TrimSpace(hostGit(t, hostSrc, "rev-parse", "HEAD"))
	hostGit(t, hostSrc, "push", "-q", "dest.git", "HEAD")
	if _, _, code := hostGitCode(t, hostSrc, "--git-dir=dest.git", "cat-file", "commit", allowedOID); code != 0 {
		t.Fatalf("host git did not install accepted commit")
	}
	write(t, hostSrc, "bad.txt", "rejected\n")
	hostGit(t, hostSrc, "add", "bad.txt")
	hostGit(t, hostSrc, "commit", "-q", "-m", "blocked")
	blockedOID := strings.TrimSpace(hostGit(t, hostSrc, "rev-parse", "HEAD"))
	if _, _, code := hostGitCode(t, hostSrc, "push", "dest.git", "HEAD"); code == 0 {
		t.Fatalf("host git unexpectedly accepted commit rejected by pre-receive")
	}
	if _, _, code := hostGitCode(t, hostSrc, "--git-dir=dest.git", "cat-file", "commit", blockedOID); code == 0 {
		t.Fatalf("host git installed quarantined object after pre-receive rejection")
	}
}

func TestEverydayExternalDiffScope(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "file.txt", "first\n")
	hostGit(t, dir, "add", "file.txt")
	hostGit(t, dir, "commit", "-q", "-m", "first commit")
	write(t, dir, "file.txt", "second\n")
	hostGit(t, dir, "add", "file.txt")
	hostGit(t, dir, "commit", "-q", "-m", "second commit")
	write(t, dir, "file.txt", "dirty\n")

	helperDir := t.TempDir()
	marker := filepath.Join(helperDir, "ext-ran")
	extScript := filepath.Join(helperDir, "ext-diff.sh")
	scriptBody := "#!/bin/sh\necho ran >\"$BASHY_TEST_DIFF_MARKER\"\nexit 0\n"
	if err := os.WriteFile(extScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BASHY_TEST_DIFF_MARKER", filepath.ToSlash(marker))
	t.Setenv("GIT_EXTERNAL_DIFF", "'"+strings.ReplaceAll(filepath.ToSlash(extScript), "'", "'\\''")+"'")

	assertServedAndNoProgramInHost := func(args ...string) {
		t.Helper()
		_ = os.Remove(marker)
		wantOut, wantErr, wantCode := hostGitCode(t, dir, args...)
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Fatalf("host git unexpectedly executed GIT_EXTERNAL_DIFF for %v", args)
		}
		res, err := Exec(context.Background(), dir, args)
		if err != nil {
			t.Fatalf("Exec(%v): unexpected refusal/err=%v", args, err)
		}
		if res.ExitCode != wantCode || res.Stdout != wantOut || res.Stderr != wantErr {
			t.Fatalf("Exec(%v): got (%d, %q, %q), want (%d, %q, %q)",
				args, res.ExitCode, res.Stdout, res.Stderr, wantCode, wantOut, wantErr)
		}
	}

	// Default (GIT_EXTERNAL_DIFF_TRUST_EXIT_CODE unset / false):
	// diff --quiet and log -p do not invoke the external program in real git, so native serves them.
	for _, trust := range []string{"", "0", "false"} {
		t.Setenv("GIT_EXTERNAL_DIFF_TRUST_EXIT_CODE", trust)
		assertServedAndNoProgramInHost("diff", "--quiet")
		assertServedAndNoProgramInHost("diff", "--cached", "--quiet")
		assertServedAndNoProgramInHost("diff", "--quiet", "HEAD^", "HEAD")
		assertServedAndNoProgramInHost("log", "-p", "-1", "HEAD")
		assertServedAndNoProgramInHost("log", "--patch", "-1", "HEAD")

		// Plain diff, pathspec "-- --quiet", and log -p --ext-diff must still refuse.
		if _, err := Exec(context.Background(), dir, []string{"diff"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("trust=%q plain diff: got %v, want ErrUnsupported", trust, err)
		}
		if _, err := Exec(context.Background(), dir, []string{"diff", "--", "--quiet"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("trust=%q diff -- --quiet: got %v, want ErrUnsupported", trust, err)
		}
		if _, err := Exec(context.Background(), dir, []string{"log", "-p", "--ext-diff", "-1", "HEAD"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("trust=%q log -p --ext-diff: got %v, want ErrUnsupported", trust, err)
		}
	}

	// With GIT_EXTERNAL_DIFF_TRUST_EXIT_CODE=1/true, real git runs the program for diff --quiet,
	// so diff --quiet must be refused, while log -p still does not run it and stays served.
	for _, trust := range []string{"1", "true"} {
		t.Setenv("GIT_EXTERNAL_DIFF_TRUST_EXIT_CODE", trust)
		_ = os.Remove(marker)
		_, hostErr, hostCode := hostGitCode(t, dir, "diff", "--quiet")
		if _, err := os.Stat(marker); err != nil || hostCode != 0 {
			t.Fatalf("trust=%q expected host git diff --quiet to run helper and trust exit 0 (code=%d err=%v stderr=%q)", trust, hostCode, err, hostErr)
		}
		if _, err := Exec(context.Background(), dir, []string{"diff", "--quiet"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("trust=%q diff --quiet: got %v, want ErrUnsupported", trust, err)
		}
		assertServedAndNoProgramInHost("log", "-p", "-1", "HEAD")
	}
}
