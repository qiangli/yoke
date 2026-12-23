package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func hostGitCmd(t *testing.T, dir string, args ...string) (string, string, int) {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("host git not installed")
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatalf("host git %v: %v", args, err)
	}
	return stdout.String(), stderr.String(), code
}

func TestSprint967PushOriginHEAD(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	src := filepath.Join(tmp, "src")

	hostGitCmd(t, tmp, "init", "-q", "--bare", remote)
	hostGitCmd(t, tmp, "init", "-q", "-b", "main", src)
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, src, "add", "a.txt")
	hostGitCmd(t, src, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "init")
	hostGitCmd(t, src, "remote", "add", "origin", remote)

	// 1. Exec("push", "origin", "HEAD") on branch main -> refs/heads/main, never refs/heads/HEAD.
	res, err := Exec(ctx, src, []string{"push", "origin", "HEAD"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec push origin HEAD: res=%+v err=%v", res, err)
	}
	refs, _, _ := hostGitCmd(t, remote, "for-each-ref", "--format=%(refname)")
	if !strings.Contains(refs, "refs/heads/main") {
		t.Fatalf("remote missing refs/heads/main: %q", refs)
	}
	if strings.Contains(refs, "refs/heads/HEAD") {
		t.Fatalf("remote has bogus refs/heads/HEAD: %q", refs)
	}

	// 2. Typed Push(Branch: "HEAD") on branch main -> updates refs/heads/main, never refs/heads/HEAD.
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, src, "add", "a.txt")
	hostGitCmd(t, src, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "second")
	if _, err := Push(PushOptions{RepoPath: src, Remote: "origin", Branch: "HEAD"}); err != nil {
		t.Fatalf("Push(Branch: HEAD): %v", err)
	}
	refs, _, _ = hostGitCmd(t, remote, "for-each-ref", "--format=%(refname)")
	if strings.Contains(refs, "refs/heads/HEAD") {
		t.Fatalf("typed Push created bogus refs/heads/HEAD: %q", refs)
	}
	srcTip, _, _ := hostGitCmd(t, src, "rev-parse", "HEAD")
	remTip, _, _ := hostGitCmd(t, remote, "rev-parse", "refs/heads/main")
	if strings.TrimSpace(srcTip) != strings.TrimSpace(remTip) {
		t.Fatalf("remote main=%q != local HEAD=%q", remTip, srcTip)
	}

	// 3. Detached HEAD: both Exec and typed Push refuse cleanly and do not create refs/heads/HEAD.
	hostGitCmd(t, src, "checkout", "-q", "--detach", "HEAD")
	res, err = Exec(ctx, src, []string{"push", "origin", "HEAD"})
	if err == nil && res.ExitCode == 0 {
		t.Fatalf("detached Exec push origin HEAD unexpectedly succeeded")
	}
	if _, err := Push(PushOptions{RepoPath: src, Remote: "origin", Branch: "HEAD"}); err == nil {
		t.Fatalf("detached typed Push(Branch: HEAD) unexpectedly succeeded")
	}
	refs, _, _ = hostGitCmd(t, remote, "for-each-ref", "--format=%(refname)")
	if strings.Contains(refs, "refs/heads/HEAD") {
		t.Fatalf("detached push created bogus refs/heads/HEAD: %q", refs)
	}
}

func TestSprint967RemoteSetURL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	hostGitCmd(t, dir, "remote", "add", "origin", "https://example.invalid/old.git")

	res, err := Exec(ctx, dir, []string{"remote", "set-url", "origin", "https://example.invalid/new.git"})
	if err != nil || res.ExitCode != 0 || res.Stdout != "" {
		t.Fatalf("remote set-url: res=%+v err=%v", res, err)
	}
	wantURL, _, _ := hostGitCmd(t, dir, "remote", "get-url", "origin")
	if strings.TrimSpace(wantURL) != "https://example.invalid/new.git" {
		t.Fatalf("host git remote get-url origin = %q", wantURL)
	}

	// Missing remote matches host git exit 2 and message.
	_, wantErr, wantCode := hostGitCmd(t, dir, "remote", "set-url", "missing", "https://example.invalid/x.git")
	res, err = Exec(ctx, dir, []string{"remote", "set-url", "missing", "https://example.invalid/x.git"})
	if err != nil || res.ExitCode != wantCode || res.Stderr != wantErr {
		t.Fatalf("missing remote: got (rc=%d, err=%q), want (rc=%d, err=%q)", res.ExitCode, res.Stderr, wantCode, wantErr)
	}

	// Unsupported flags decline loudly.
	if _, err := Exec(ctx, dir, []string{"remote", "set-url", "--push", "origin", "https://example.invalid/p.git"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported for --push, got %v", err)
	}
}

func TestSprint967LogRangeAndGrep(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	commit := func(file, msg, when string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(msg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		hostGitCmd(t, dir, "add", file)
		cmd := exec.Command("git", "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", msg)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+when, "GIT_COMMITTER_DATE="+when)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit %q: %v\n%s", msg, err, out)
		}
	}
	commit("f1", "base commit", "2026-01-01T00:00:00Z")
	commit("f2", "feat: add Copilot support", "2026-01-02T00:00:00Z")
	hostGitCmd(t, dir, "checkout", "-q", "-b", "side", "HEAD~1")
	commit("f3", "fix: Grok timeout", "2026-01-03T00:00:00Z")
	hostGitCmd(t, dir, "checkout", "-q", "main")
	commit("f4", "feat: add Grok and Copilot", "2026-01-04T00:00:00Z")

	cases := [][]string{
		{"log", "--oneline", "side..main"},
		{"log", "--oneline", "^side", "main"},
		{"log", "--oneline", "side...main"},
		{"log", "--oneline", "--grep=Copilot"},
		{"log", "--oneline", "-i", "--grep=copilot"},
		{"log", "--oneline", "--grep=Grok", "--grep=Copilot", "--all-match"},
		{"log", "--oneline", "--grep=Copilot", "--invert-grep"},
		{"log", "--oneline", "-n", "1", "--grep=feat"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			wantOut, _, wantCode := hostGitCmd(t, dir, args...)
			res, err := Exec(ctx, dir, args)
			if err != nil {
				t.Fatalf("Exec %v failed: %v", args, err)
			}
			if res.ExitCode != wantCode || res.Stdout != wantOut {
				t.Fatalf("git %v\n got (rc=%d):\n%s\nwant (rc=%d):\n%s", args, res.ExitCode, res.Stdout, wantCode, wantOut)
			}
		})
	}
}

func TestSprint967ConfigFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	modFile := filepath.Join(dir, ".gitmodules")
	body := "[submodule \"alpha\"]\n\tpath = alpha\n\turl = https://example.invalid/alpha.git\n[submodule \"beta\"]\n\tpath = deps/beta\n\turl = https://example.invalid/beta.git\n"
	if err := os.WriteFile(modFile, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"config", "-f", ".gitmodules", "--get", "submodule.alpha.path"},
		{"config", "--file", ".gitmodules", "--get", "submodule.alpha.url"},
		{"config", "-f", ".gitmodules", "--get", "submodule.missing.path"},
		{"config", "-f", ".gitmodules", "--get-regexp", `^submodule\..*\.path$`},
		{"config", "-f", ".gitmodules", "--list"},
		{"config", "-f", ".gitmodules", "-l"},
		{"config", "-f", "does-not-exist", "--list"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			wantOut, _, wantCode := hostGitCmd(t, dir, args...)
			res, err := Exec(ctx, dir, args)
			if err != nil {
				t.Fatalf("Exec %v failed: %v", args, err)
			}
			if res.ExitCode != wantCode || res.Stdout != wantOut {
				t.Fatalf("git %v\n got (rc=%d):\n%q\nwant (rc=%d):\n%q", args, res.ExitCode, res.Stdout, wantCode, wantOut)
			}
		})
	}
	// Write with -f and read back with host git.
	res, err := Exec(ctx, dir, []string{"config", "-f", ".gitmodules", "submodule.alpha.branch", "main"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("config -f write: res=%+v err=%v", res, err)
	}
	got, _, code := hostGitCmd(t, dir, "config", "-f", ".gitmodules", "--get", "submodule.alpha.branch")
	if code != 0 || strings.TrimSpace(got) != "main" {
		t.Fatalf("host git read-back = %q (rc=%d)", got, code)
	}
}

func TestSprint967StatusLongUallIgnored(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("ig.txt\nigdir/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, dir, "add", ".gitignore")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "init")
	if err := os.MkdirAll(filepath.Join(dir, "igdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "udir"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "ig.txt"), []byte("x\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "igdir", "f.txt"), []byte("x\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "udir", "u.txt"), []byte("x\n"), 0o644)

	for _, args := range [][]string{
		{"status", "-uall"},
		{"status", "-uall", "--ignored"},
	} {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			wantOut, _, wantCode := hostGitCmd(t, dir, args...)
			res, err := Exec(ctx, dir, args)
			if err != nil {
				t.Fatalf("Exec %v failed: %v", args, err)
			}
			if res.ExitCode != wantCode || res.Stdout != wantOut {
				t.Fatalf("git %v\n got (rc=%d):\n%s\nwant (rc=%d):\n%s", args, res.ExitCode, res.Stdout, wantCode, wantOut)
			}
		})
	}
}

func TestSprint967DiffCheck(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	hostGitCmd(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, dir, "add", "a")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "init")

	// Clean tree -> exit 0, empty stdout.
	wantOut, _, wantCode := hostGitCmd(t, dir, "diff", "--check")
	res, err := Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("clean diff --check: got (rc=%d, %q, err=%v), want (rc=%d, %q)", res.ExitCode, res.Stdout, err, wantCode, wantOut)
	}

	// Trailing whitespace, space before tab, and conflict marker -> exit 2 matching host git.
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok  \n \tbad\n<<<<<<< HEAD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOut, _, wantCode = hostGitCmd(t, dir, "diff", "--check")
	res, err = Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("dirty diff --check:\n got (rc=%d):\n%s\nwant (rc=%d):\n%s\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
	}
}
