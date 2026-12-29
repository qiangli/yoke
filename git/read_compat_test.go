package git

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLogCustomFormatParity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-02T03:04:05+05:30")
	t.Setenv("GIT_COMMITTER_DATE", "2021-02-03T04:05:06-04:00")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "multi-line\nsubject", "-m", "body\nsecond line")
	hostGit(t, dir, "tag", "release")
	for _, placeholder := range []string{"%H", "%h", "%s", "%b", "%B", "%B----", "%an", "%ae", "%ad", "%ci", "%cI",
		"%ct", "%at", "%cs", "%as", "%aD", "%cD", "%ai", "%aI", "%cd", "%cn", "%ce", "%ct:%at:%H", "%n", "%%", ""} {
		for _, option := range []string{"--format=", "--pretty=format:", "--pretty=tformat:", "--format=format:"} {
			t.Run(option+placeholder, func(t *testing.T) {
				args := []string{"log", "-3", option + placeholder}
				want := hostGit(t, dir, args...)
				got, err := Exec(context.Background(), dir, args)
				if err != nil || got.ExitCode != 0 || got.Stdout != want || got.Stderr != "" {
					t.Fatalf("git %v = %+v, %v, want stdout %q", args, got, err, want)
				}
			})
		}
	}
}

// TestLogDatePlaceholdersParity pins the date placeholders against host git
// (git-log(1) PRETTY FORMATS) at the offsets where a naive formatter
// diverges: +0000 (strict ISO prints "Z"), a
// negative half-hour offset, and a +14:00 offset.
func TestLogDatePlaceholdersParity(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, date := range []string{"2024-06-07T08:09:10+00:00", "2019-11-30T23:59:59-09:30", "2038-01-19T03:14:08+14:00"} {
		dir := t.TempDir()
		t.Setenv("GIT_AUTHOR_DATE", date)
		t.Setenv("GIT_COMMITTER_DATE", date)
		hostGit(t, dir, "init", "-q", "-b", "main")
		hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "dated")
		for _, placeholder := range []string{"%ct", "%at", "%cs", "%as", "%cI", "%aI", "%ci", "%ai", "%cD", "%aD", "%cd", "%ad"} {
			t.Run(date+placeholder, func(t *testing.T) {
				args := []string{"log", "--format=" + placeholder}
				want := hostGit(t, dir, args...)
				// Strict ISO at a zero offset: current git prints "Z", an
				// older host git (2.43 on the gate host) prints "+00:00".
				// The engine follows current git, so the older spelling is
				// read as the same instant (umbrella todo b0f81504).
				if placeholder == "%cI" || placeholder == "%aI" {
					if older, ok := strings.CutSuffix(want, "+00:00\n"); ok {
						want = older + "Z\n"
					}
				}
				got, err := Exec(context.Background(), dir, args)
				if err != nil || got.ExitCode != 0 || got.Stdout != want || got.Stderr != "" {
					t.Fatalf("git %v = %+v, %v, want stdout %q", args, got, err, want)
				}
			})
		}
	}
}

func TestLogWallClockDatesParity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "none"))
	hostGit(t, dir, "init", "-q", "-b", "main")
	now := time.Now().Truncate(time.Minute)
	for _, hours := range []int{-48, 2, 28, 72, 144, 360, 1650, 8000, 12345, 26000, 62000} {
		t.Setenv("GIT_AUTHOR_DATE", now.Add(-time.Duration(hours)*time.Hour).In(time.FixedZone("", 19800)).Format(time.RFC3339))
		t.Setenv("GIT_COMMITTER_DATE", now.Add(-time.Duration(hours)*time.Hour).Format(time.RFC3339))
		hostGit(t, dir, "commit", "--allow-empty", "-qm", "dated")
	}
	for _, date := range []string{"short", "iso", "relative", "format:%Y-%m-%d %H:%M:%S %z", "format:%F %T %s"} {
		for _, args := range [][]string{{"log", "--date=" + date}, {"log", "--date=" + date, "--format=%ad %cd %ar %cr %ah %ch %aI"}} {
			compareLog(t, dir, args...)
		}
	}
}

func compareLog(t *testing.T, dir string, args ...string) {
	t.Helper()
	want := hostGit(t, dir, args...)
	got, err := Exec(t.Context(), dir, args)
	if err != nil || got.ExitCode != 0 || got.Stderr != "" || got.Stdout != want {
		t.Errorf("%v: got %+v %v, want %q", args, got, err, want)
	}
}

func TestLogDecorationDecline(t *testing.T) {
	dir := setupTestRepo(t)
	if _, err := ExecOrExternal(t.Context(), dir, []string{"log", "--format=%d"}, false); !errors.Is(err, ErrUnsupported) {
		t.Error("unimplemented decoration should decline")
	}
}

func bareRemoteFixture(t *testing.T) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "initial")
	hostGit(t, dir, "branch", "topic/other")
	hostGit(t, dir, "tag", "-a", "v1", "-m", "release")
	bare := filepath.Join(dir, "remote.git")
	hostGit(t, dir, "clone", "-q", "--bare", dir, bare)
	urlPath := filepath.ToSlash(bare)
	if filepath.VolumeName(bare) != "" {
		urlPath = "/" + urlPath
	}
	return dir, bare, (&url.URL{Scheme: "file", Path: urlPath}).String()
}

func TestNativeLsRemoteParity(t *testing.T) {
	dir, _, remote := bareRemoteFixture(t)
	hostGit(t, dir, "remote", "add", "origin", remote)
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"all", []string{remote}, 0},
		{"relative path", []string{"-q", "remote.git"}, 0},
		{"named tags", []string{"--tags", "origin"}, 0},
		{"symref HEAD", []string{"--symref", remote, "HEAD"}, 0},
		{"symref origin HEAD", []string{"--symref", "origin", "HEAD"}, 0},
		{"symref heads", []string{"--symref", "--heads", remote}, 0},
		{"exact", []string{remote, "refs/heads/main"}, 0},
		{"character class", []string{remote, "ma[!x]n"}, 0},
		{"tail glob", []string{remote, "topic/*"}, 0},
		{"multiple patterns", []string{remote, "main", "v1*"}, 0},
		{"heads", []string{"--heads", remote}, 0},
		{"heads short", []string{"-h", remote}, 0},
		{"tags", []string{"--tags", remote}, 0},
		{"tags short", []string{"-t", remote}, 0},
		{"no match", []string{remote, "nonexistent"}, 0},
		{"exit-code", []string{"--exit-code", remote, "nonexistent"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"ls-remote"}, tc.args...)
			var want string
			if tc.code == 0 {
				want = hostGit(t, dir, args...)
			}
			got, err := Exec(context.Background(), dir, args)
			if err != nil || got.ExitCode != tc.code || got.Stdout != want || got.Stderr != "" {
				t.Fatalf("git %v = %+v, %v, want exit %d and stdout %q", args, got, err, tc.code, want)
			}
		})
	}
}

func TestLsRemoteHonorsSSHCommand(t *testing.T) {
	dir, bare, remote := bareRemoteFixture(t)
	want := hostGit(t, dir, "ls-remote", remote, "refs/heads/main")

	// Exercise host Git's SSH-command handling through a local upload-pack.
	// A reserved hostname ensures the fixture never needs a remote server.
	t.Setenv("GIT_SSH_COMMAND", `exec git upload-pack "$YOKE_TEST_BARE_REMOTE" #`)
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	t.Setenv("YOKE_TEST_BARE_REMOTE", bare)
	args := []string{"-C", dir, "ls-remote", "git@example.invalid:repo.git", "refs/heads/main"}
	got, err := ExecOrExternal(context.Background(), dir, args, true)
	if err != nil || got.ExitCode != 0 || got.Stdout != want || got.Stderr != "" {
		t.Fatalf("git %v = %+v, %v, want stdout %q", args, got, err, want)
	}
}
