package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHelperBashyGit(t *testing.T) {
	if os.Getenv("YOKE_TEST_BASHY_GIT_HELPER") != "1" {
		return
	}
	var gitArgs []string
	for i, a := range os.Args {
		if a == "--" {
			gitArgs = os.Args[i+1:]
			break
		}
	}
	CLIName = "bashy git"
	dir := os.Getenv("YOKE_TEST_GIT_DIR")
	var (
		res *ExecResult
		err error
	)
	if os.Getenv("YOKE_TEST_HELPER_MODE") == "compat" {
		res, err = ExecOrExternal(context.Background(), dir, gitArgs, false)
	} else {
		res, err = RunExternal(context.Background(), dir, gitArgs)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if res.Stdout != "" {
		fmt.Fprint(os.Stdout, res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
	}
	os.Exit(res.ExitCode)
}

func writeReenteringGitShim(t *testing.T, binDir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		shim := filepath.Join(binDir, "git.cmd")
		body := "@echo off\r\n" +
			">> \"%YOKE_TEST_SHIM_COUNT%\" echo x\r\n" +
			"\"%YOKE_TEST_SELF%\" -test.run=^TestHelperBashyGit$ -- %*\r\n" +
			"exit /b %ERRORLEVEL%\r\n"
		if err := os.WriteFile(shim, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return shim
	}
	shim := filepath.Join(binDir, "git")
	body := "#!/bin/sh\n" +
		"printf 'x\\n' >> \"$YOKE_TEST_SHIM_COUNT\"\n" +
		"exec \"$YOKE_TEST_SELF\" -test.run='^TestHelperBashyGit$' -- \"$@\"\n"
	if err := os.WriteFile(shim, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return shim
}

func writeEchoMarkerGitShim(t *testing.T, binDir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		shim := filepath.Join(binDir, "git.cmd")
		body := "@echo off\r\n" +
			">> \"%YOKE_TEST_SHIM_COUNT%\" echo x\r\n" +
			"echo %BASHY_GIT_HOST_FALLBACK%\r\n"
		if err := os.WriteFile(shim, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return shim
	}
	shim := filepath.Join(binDir, "git")
	body := "#!/bin/sh\n" +
		"printf 'x\\n' >> \"$YOKE_TEST_SHIM_COUNT\"\n" +
		"printf '%s\\n' \"$BASHY_GIT_HOST_FALLBACK\"\n"
	if err := os.WriteFile(shim, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return shim
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0
	}
	return len(strings.Split(s, "\n"))
}

func withCLIName(t *testing.T, name string) {
	t.Helper()
	prev := CLIName
	CLIName = name
	t.Cleanup(func() { CLIName = prev })
}

func TestRunHost_ShimReenteringBashyGitFailsFast(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dir := makeTwoCommitRepo(t)
	binDir := t.TempDir()
	shim := writeReenteringGitShim(t, binDir)
	withCLIName(t, "bashy git")

	t.Setenv(HostFallbackEnv, "")
	t.Setenv("YOKE_TEST_BASHY_GIT_HELPER", "1")
	t.Setenv("YOKE_TEST_SELF", self)
	t.Setenv("YOKE_TEST_GIT_DIR", dir)
	// Place the shim FIRST on PATH ahead of any real host git, reproducing the
	// gate-host release environment where a 'git -> bashy git' shim led PATH.
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cases := []struct {
		name string
		mode string
		args []string
		call func(ctx context.Context, dir string, args []string) (*ExecResult, error)
	}{
		{
			name: "RunExternal_log_show_signature",
			mode: "external",
			args: []string{"-c", "log.showsignature=false", "log", "--show-signature", "-1"},
			call: RunExternal,
		},
		{
			name: "RunExternal_version",
			mode: "external",
			args: []string{"--version"},
			call: RunExternal,
		},
		{
			name: "ExecOrExternal_compatibility_fallback",
			mode: "compat",
			args: []string{"ls-remote", "git@example.invalid:repo.git", "refs/heads/main"},
			call: func(ctx context.Context, dir string, args []string) (*ExecResult, error) {
				return ExecOrExternal(ctx, dir, args, false)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			countFile := filepath.Join(t.TempDir(), "count.txt")
			t.Setenv("YOKE_TEST_SHIM_COUNT", countFile)
			t.Setenv("YOKE_TEST_HELPER_MODE", tc.mode)

			if tc.mode == "compat" {
				t.Setenv("GIT_SSH_COMMAND", "ssh")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			res, err := tc.call(ctx, dir, tc.args)
			if tc.mode == "compat" {
				if err == nil || !strings.Contains(err.Error(), "nothing was changed") || countLines(t, countFile) != 0 {
					t.Fatalf("implicit host invocation: result=%v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.ExitCode != 128 {
				t.Fatalf("exit code = %d, want 128 (stderr=%q)", res.ExitCode, res.Stderr)
			}
			if calls := countLines(t, countFile); calls != 1 {
				t.Fatalf("shim invocation count = %d, want 1 (must stop on first re-entry)", calls)
			}
			for _, want := range []string{
				HostFallbackEnv + "=",
				filepath.Base(shim),
				"re-entered bashy git",
				"put a real git first on PATH, or use a native form",
			} {
				if !strings.Contains(res.Stderr, want) {
					t.Errorf("stderr %q missing %q", res.Stderr, want)
				}
			}
		})
	}

	t.Run("native_form_still_succeeds_without_invoking_shim", func(t *testing.T) {
		countFile := filepath.Join(t.TempDir(), "count.txt")
		t.Setenv("YOKE_TEST_SHIM_COUNT", countFile)
		res, err := RunExternal(context.Background(), dir, []string{"status", "--short"})
		if err != nil {
			t.Fatalf("native status: %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("native status exit %d: %s", res.ExitCode, res.Stderr)
		}
		if calls := countLines(t, countFile); calls != 0 {
			t.Fatalf("native form invoked PATH git shim %d times, want 0", calls)
		}
	})
}

func TestRunHost_RefusesWhenGitResolvesToSelf(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	dir := makeTwoCommitRepo(t)
	binDir := t.TempDir()
	withCLIName(t, "bashy git")
	t.Setenv(HostFallbackEnv, "")

	gitName := "git"
	if runtime.GOOS == "windows" {
		gitName = "git.exe"
	}
	gitLink := filepath.Join(binDir, gitName)
	if err := os.Symlink(self, gitLink); err != nil {
		if linkErr := os.Link(self, gitLink); linkErr != nil {
			t.Fatalf("neither symlink (%v) nor hardlink (%v) succeeded", err, linkErr)
		}
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	res, err := RunExternal(context.Background(), dir, []string{"--version"})
	if err != nil {
		t.Fatalf("RunExternal: %v", err)
	}
	if res.ExitCode != 128 {
		t.Fatalf("exit code = %d, want 128 (stderr=%q)", res.ExitCode, res.Stderr)
	}
	for _, want := range []string{
		"resolves to the running bashy executable",
		gitLink,
		"put a real git first on PATH, or use a native form",
	} {
		if !strings.Contains(res.Stderr, want) {
			t.Errorf("stderr %q missing %q", res.Stderr, want)
		}
	}

	t.Run("default_cli_name_uses_executable_basename", func(t *testing.T) {
		withCLIName(t, "git")
		fakeSelfDir := t.TempDir()
		selfName := "bashy"
		if runtime.GOOS == "windows" {
			selfName = "bashy.exe"
		}
		fakeSelf := filepath.Join(fakeSelfDir, selfName)
		if err := os.WriteFile(fakeSelf, []byte("self"), 0o755); err != nil {
			t.Fatal(err)
		}
		onlyDir := t.TempDir()
		fakeGit := filepath.Join(onlyDir, gitName)
		if err := os.Symlink(fakeSelf, fakeGit); err != nil {
			if linkErr := os.Link(fakeSelf, fakeGit); linkErr != nil {
				t.Fatalf("neither symlink (%v) nor hardlink (%v) succeeded", err, linkErr)
			}
		}
		prevExec := currentExecutable
		currentExecutable = func() (string, error) { return fakeSelf, nil }
		t.Cleanup(func() { currentExecutable = prevExec })
		t.Setenv("PATH", onlyDir)

		res, err := RunExternal(context.Background(), dir, []string{"--version"})
		if err != nil {
			t.Fatalf("RunExternal: %v", err)
		}
		if res.ExitCode != 128 || !strings.Contains(res.Stderr, "resolves to the running bashy executable") {
			t.Fatalf("got exit=%d stderr=%q", res.ExitCode, res.Stderr)
		}
	})
}

func TestRunHost_FallbackMarkerEnvTable(t *testing.T) {
	dir := makeTwoCommitRepo(t)
	binDir := t.TempDir()
	shim := writeEchoMarkerGitShim(t, binDir)
	withCLIName(t, "bashy git")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	cases := []struct {
		name      string
		envVal    string
		wantExit  int
		wantCalls int
		wantSub   string
	}{
		{
			name:      "unset_runs_host_and_exports_marker",
			envVal:    "",
			wantExit:  0,
			wantCalls: 1,
		},
		{
			name:      "zero_runs_host_and_exports_marker",
			envVal:    "0",
			wantExit:  0,
			wantCalls: 1,
		},
		{
			name:      "one_refuses_before_exec",
			envVal:    "1",
			wantExit:  128,
			wantCalls: 0,
			wantSub:   HostFallbackEnv + "=1",
		},
		{
			name:      "path_marker_refuses_before_exec_and_names_path",
			envVal:    "/opt/shim/git",
			wantExit:  128,
			wantCalls: 0,
			wantSub:   HostFallbackEnv + "=/opt/shim/git",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			countFile := filepath.Join(t.TempDir(), "count.txt")
			t.Setenv("YOKE_TEST_SHIM_COUNT", countFile)
			t.Setenv(HostFallbackEnv, tc.envVal)

			res, err := RunExternal(context.Background(), dir, []string{"--version"})
			if err != nil {
				t.Fatalf("RunExternal: %v", err)
			}
			if res.ExitCode != tc.wantExit {
				t.Fatalf("exit code = %d, want %d (stderr=%q)", res.ExitCode, tc.wantExit, res.Stderr)
			}
			if calls := countLines(t, countFile); calls != tc.wantCalls {
				t.Fatalf("shim calls = %d, want %d", calls, tc.wantCalls)
			}
			if tc.wantExit == 0 {
				gotMarker := strings.TrimSpace(res.Stdout)
				if !isSameExecutable(shim, gotMarker) && gotMarker != shim {
					t.Fatalf("child saw %s=%q, want %q", HostFallbackEnv, gotMarker, shim)
				}
			} else {
				for _, want := range []string{
					tc.wantSub,
					"re-entered bashy git",
					"put a real git first on PATH, or use a native form",
				} {
					if !strings.Contains(res.Stderr, want) {
						t.Errorf("stderr %q missing %q", res.Stderr, want)
					}
				}
			}
		})
	}
}
