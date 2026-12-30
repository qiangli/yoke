package git

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestShowPatchWithSummaryDeclines: git prints the summary and then the
// patch for `show --stat --patch`. The engine prints one or the other, so it
// declines the pair rather than answer with half.
func TestShowPatchWithSummaryDeclines(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	for _, args := range [][]string{{"--patch", "--stat"}, {"--stat", "--patch"}, {"--name-only", "--patch"}} {
		if got, err := nativeShow(context.Background(), dir, args); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%v: %+v %v", args, got, err)
		}
	}
	for _, args := range [][]string{{"--patch"}, {"-s", "--patch"}, {"--patch", "-s"}, {"--stat"}} {
		if _, err := nativeShow(context.Background(), dir, args); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// TestConfinedUnservedForm: a form the engine declines is answered in the
// child with one sentence, and never with a next step that the gateway
// refuses. Unconfined, the caller still gets ErrUnsupported to act on.
func TestConfinedUnservedForm(t *testing.T) {
	needHostGit(t)
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	hostGit(t, dir, "commit", "-q", "--allow-empty", "-m", "first")
	args := []string{"show", "--stat", "--patch"}
	if got, err := Exec(context.Background(), dir, args); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unconfined: %+v %v", got, err)
	}
	t.Setenv(gitConfinedEnv, dir)
	got, err := Exec(context.Background(), dir, args)
	if err != nil || got == nil || got.ExitCode != 1 || got.Stdout != "" ||
		got.Stderr != "This form of git show is not available from away. Try it with fewer options, or read it at the machine.\n" {
		t.Fatalf("confined: %+v %v", got, err)
	}
	if got, err := Exec(context.Background(), dir, []string{"show", "-s"}); err != nil || got.ExitCode != 0 || !strings.Contains(got.Stdout, "first") {
		t.Fatalf("served form: %+v %v", got, err)
	}
}
