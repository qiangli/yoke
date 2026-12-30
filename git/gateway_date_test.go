package git

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayRelativeDates(t *testing.T) {
	now := time.Now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	for s, want := range map[string]time.Time{"midnight": midnight, "today": now, "yesterday": now.AddDate(0, 0, -1), "3 days ago": now.AddDate(0, 0, -3)} {
		got, err := parseGitDate(s)
		if err != nil || got.Sub(want) > time.Second || want.Sub(got) > time.Second {
			t.Errorf("%s: %v %v", s, got, err)
		}
	}
}

func TestGatewayShowOptions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	base, err := nativeShow(context.Background(), dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"--patch", "--no-ext-diff", "--no-color", "--color=never"} {
		got, err := nativeShow(context.Background(), dir, []string{option})
		if err != nil || got.Stdout != base.Stdout {
			t.Errorf("%s: %+v %v", option, got, err)
		}
	}
}

func TestConfinedInvalidDate(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	t.Setenv(gitConfinedEnv, dir)
	for _, flag := range []string{"--since=unreadable", "--after=unreadable", "--before=unreadable"} {
		got, err := Exec(context.Background(), dir, []string{"log", flag})
		if err != nil || got == nil || got.ExitCode == 0 || !strings.Contains(got.Stderr, "use --since=2026-12-30 or --since=yesterday") || strings.Contains(got.Stderr, "--external") {
			t.Errorf("%s: %+v %v", flag, got, err)
		}
	}
}

func TestConfinedReadPanic(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	hostGit(t, dir, "init", "-q", "-b", "main")
	t.Setenv(gitConfinedEnv, dir)
	original := execHandlers["status"]
	execHandlers["status"] = func(context.Context, string, []string) (*ExecResult, error) { panic("private path") }
	defer func() { execHandlers["status"] = original }()
	got, err := Exec(context.Background(), dir, []string{"status"})
	if err != nil || got == nil || got.ExitCode != 1 || strings.Contains(got.Stderr, "private path") || !strings.Contains(got.Stderr, "could not") {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestConfinedShowLargeBlob(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	hostGit(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "data.txt"), bytes.Repeat([]byte("x"), 9<<20), 0600); err != nil {
		t.Fatal(err)
	}
	hostGit(t, dir, "add", "data.txt")
	hostGit(t, dir, "commit", "-q", "-m", "large")
	t.Setenv(gitConfinedEnv, dir)
	got, err := Exec(context.Background(), dir, []string{"show", "HEAD:data.txt"})
	if err != nil || got == nil || got.Stdout != "data.txt: too large to show from away (9 MB)\n" {
		t.Fatalf("result size %d, %v", len(got.Stdout), err)
	}
}
