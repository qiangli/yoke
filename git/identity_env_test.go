package git

import (
	"strings"
	"testing"
)

func TestEnvironmentOverridesEmptyIdentity(t *testing.T) {
	dir := safetyRepo(t)

	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+role+"_NAME", role)
		t.Setenv("GIT_"+role+"_EMAIL", role+"@example.invalid")
	}
	if r := safetyExec(t, dir, "-c", "user.name=", "-c", "user.email=", "commit", "--allow-empty", "-m", "identity"); r.ExitCode != 0 {
		t.Fatal(r.Stderr)
	}
	if got := strings.TrimSpace(mustRealGit(t, dir, "log", "-1", "--format=%an %ae %cn %ce")); got != "AUTHOR AUTHOR@example.invalid COMMITTER COMMITTER@example.invalid" {
		t.Fatal(got)
	}
}
