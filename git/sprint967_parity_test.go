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
	// Writes with -f are refused (never rewrite/corrupt the file).
	if _, err := Exec(ctx, dir, []string{"config", "-f", ".gitmodules", "submodule.alpha.branch", "main"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("config -f write: expected ErrUnsupported, got %v", err)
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

	// Review item (5): 8-char heading and =======x are NOT markers; both faults on one line; trailing CR; blank line at EOF.
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok\n \tbad  \n========\n=======x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOut, _, wantCode = hostGitCmd(t, dir, "diff", "--check")
	res, err = Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("diff --check markers+both:\n got (rc=%d):\n%q\nwant (rc=%d):\n%q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOut, _, wantCode = hostGitCmd(t, dir, "diff", "--check")
	res, err = Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("diff --check trailing CR:\n got (rc=%d):\n%q\nwant (rc=%d):\n%q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(ctx, dir, []string{"diff", "--check"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff --check blank EOF: expected ErrUnsupported, got %v", err)
	}

	// Final review (c): ||||||| marker, tab-space-tab indent, marker+trailing WS refused, path with space.
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("||||||| base\n\t \tx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOut, _, wantCode = hostGitCmd(t, dir, "diff", "--check")
	res, err = Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("diff --check ||||||| + tab-space-tab:\n got (rc=%d):\n%q\nwant (rc=%d):\n%q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("<<<<<<< HEAD  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(ctx, dir, []string{"diff", "--check"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff --check marker+trailing WS: expected ErrUnsupported, got %v", err)
	}

	spaceFile := filepath.Join(dir, "sp ace")
	if err := os.WriteFile(spaceFile, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGitCmd(t, dir, "add", "sp ace")
	hostGitCmd(t, dir, "-c", "user.name=T", "-c", "user.email=t@e.invalid", "commit", "-q", "-m", "space file")
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spaceFile, []byte("ok  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantOut, _, wantCode = hostGitCmd(t, dir, "diff", "--check")
	res, err = Exec(ctx, dir, []string{"diff", "--check"})
	if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
		t.Fatalf("diff --check path with space:\n got (rc=%d):\n%q\nwant (rc=%d):\n%q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
	}
}

func TestSprint967ReviewRegressions(t *testing.T) {
	ctx := context.Background()

	// (1) config -f FILE KEY VALUE must refuse (never rewrite/corrupt file).
	t.Run("config_file_write_refused", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, ".gitmodules")
		orig := "# keep comment\n[submodule \"alpha\"]\n\tpath = alpha\n\turl = https://example.invalid/alpha.git\n"
		if err := os.WriteFile(cfg, []byte(orig), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Exec(ctx, dir, []string{"config", "-f", ".gitmodules", "submodule.alpha.branch", "main"}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("expected ErrUnsupported for config -f write, got %v", err)
		}
		after, _ := os.ReadFile(cfg)
		if string(after) != orig {
			t.Fatalf("config -f write mutated file:\n got: %q\nwant: %q", string(after), orig)
		}
	})

	// (6) config -f --list prints 'flag' (not 'flag=') and strips inline comments (final review b).
	t.Run("config_file_list_valueless_flag", func(t *testing.T) {
		dir := t.TempDir()
		cfg := filepath.Join(dir, "cfg")
		if err := os.WriteFile(cfg, []byte("[sec]\n\tflag\n\tempty =\n\tName = one ; note\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		wantOut, _, wantCode := hostGitCmd(t, dir, "config", "-f", "cfg", "--list")
		res, err := Exec(ctx, dir, []string{"config", "-f", "cfg", "--list"})
		if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
			t.Fatalf("config -f --list:\n got (rc=%d): %q\nwant (rc=%d): %q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
		}
	})

	// (3) log --grep uses BRE line-by-line; (4) log two positive revs refused, ^A alone empty.
	t.Run("log_bre_and_revs", func(t *testing.T) {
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
		commit("f1", "alpha line\n\nSprint: #967", "2026-01-01T00:00:00Z")
		commit("f2", "fix(git): one", "2026-01-02T00:00:00Z")
		commit("f3", "fixgit two", "2026-01-03T00:00:00Z")
		commit("f4", "check a+b sum", "2026-01-04T00:00:00Z")
		hostGitCmd(t, dir, "checkout", "-q", "-b", "side", "HEAD~2")
		commit("f5", "first on side", "2026-01-05T00:00:00Z")
		hostGitCmd(t, dir, "checkout", "-q", "main")

		grepCases := [][]string{
			{"log", "--oneline", "--grep=fix(git)"},
			{"log", "--oneline", "--grep=a+b"},
			{"log", "--oneline", "--grep=^Sprint:"},
			{"log", "--oneline", "--grep=sum$"},
			{"log", "--oneline", `--grep=alpha\|first`},
		}
		for _, args := range grepCases {
			wantOut, _, wantCode := hostGitCmd(t, dir, args...)
			res, err := Exec(ctx, dir, args)
			if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
				t.Fatalf("git %v\n got (rc=%d):\n%q\nwant (rc=%d):\n%q\nerr=%v", args, res.ExitCode, res.Stdout, wantCode, wantOut, err)
			}
		}

		// ^A alone prints nothing.
		wantOut, _, wantCode := hostGitCmd(t, dir, "log", "--oneline", "^side")
		res, err := Exec(ctx, dir, []string{"log", "--oneline", "^side"})
		if err != nil || res.ExitCode != wantCode || res.Stdout != wantOut {
			t.Fatalf("git log ^side:\n got (rc=%d): %q\nwant (rc=%d): %q\nerr=%v", res.ExitCode, res.Stdout, wantCode, wantOut, err)
		}

		// Final review (a): unsupported BRE patterns must be refused.
		for _, badPat := range []string{"$f", `\<one\>`, "^*a", `a\n`, "[^a-z ]$"} {
			args := []string{"log", "--oneline", "--grep=" + badPat}
			if _, err := Exec(ctx, dir, args); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("expected ErrUnsupported for %v, got %v", args, err)
			}
		}

		// Two positive revisions must be refused.
		for _, args := range [][]string{
			{"log", "--oneline", "main", "side"},
			{"log", "--oneline", "side..main", "side"},
		} {
			if _, err := Exec(ctx, dir, args); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("expected ErrUnsupported for %v, got %v", args, err)
			}
		}
	})
}
