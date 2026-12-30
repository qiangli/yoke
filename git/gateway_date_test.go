package git

import (
	"context"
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
