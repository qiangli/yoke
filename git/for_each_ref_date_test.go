package git

import (
	"context"
	"testing"
)

// The release checks of bashy read the date of a tag this way.
func TestForEachRefCreatorDateShort(t *testing.T) {
	dir := t.TempDir()
	mustRealGit(t, dir, "init", "-q", "-b", "main")
	mustRealGit(t, dir, "config", "user.name", "t")
	mustRealGit(t, dir, "config", "user.email", "t@example.invalid")
	// Close to midnight in another time zone: the date is the writer's own.
	t.Setenv("GIT_COMMITTER_DATE", "2024-03-01T23:30:00-0800")
	mustRealGit(t, dir, "commit", "-q", "--allow-empty", "-m", "one")
	mustRealGit(t, dir, "tag", "light")
	t.Setenv("GIT_COMMITTER_DATE", "2025-01-01T00:30:00+0900")
	mustRealGit(t, dir, "tag", "-a", "v1.0.0", "-m", "one")
	t.Setenv("GIT_COMMITTER_DATE", "2026-02-03T12:00:00+0000")
	mustRealGit(t, dir, "tag", "-a", "of-tag", "-m", "a tag of a tag", "v1.0.0")
	mustRealGit(t, dir, "tag", "tree", "HEAD^{tree}")

	args := []string{"for-each-ref", "--format=%(refname) %(creatordate:short)"}
	want := mustRealGit(t, dir, args...)
	got, err := Exec(context.Background(), dir, args)
	if err != nil || got.ExitCode != 0 {
		t.Fatalf("for-each-ref: %v %+v", err, got)
	}
	if got.Stdout != want {
		t.Fatalf("got\n%swant\n%s", got.Stdout, want)
	}
}
