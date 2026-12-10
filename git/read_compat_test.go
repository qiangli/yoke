package git

import (
	"context"
	"net/url"
	"path/filepath"
	"testing"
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
	for _, placeholder := range []string{"%H", "%h", "%s", "%b", "%B", "%B----", "%an", "%ae", "%ad", "%ar", "%ci", "%cI", "%d", "%n", "%%", ""} {
		for _, option := range []string{"--format=", "--pretty=format:", "--pretty=tformat:", "--format=format:"} {
			t.Run(option+placeholder, func(t *testing.T) {
				args := []string{"log", "-3", option + placeholder}
				want := hostGit(t, dir, args...)
				var got *ExecResult
				var err error
				if placeholder == "%ar" || placeholder == "%d" {
					got, err = ExecOrExternal(context.Background(), dir, args, false)
				} else {
					got, err = Exec(context.Background(), dir, args)
				}
				if err != nil || got.ExitCode != 0 || got.Stdout != want || got.Stderr != "" {
					t.Fatalf("git %v = %+v, %v, want stdout %q", args, got, err, want)
				}
			})
		}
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
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"all", []string{remote}, 0},
		{"exact", []string{remote, "refs/heads/main"}, 0},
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
	got, err := ExecOrExternal(context.Background(), dir, args, false)
	if err != nil || got.ExitCode != 0 || got.Stdout != want || got.Stderr != "" {
		t.Fatalf("git %v = %+v, %v, want stdout %q", args, got, err, want)
	}
}
