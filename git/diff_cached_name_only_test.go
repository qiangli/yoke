package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDiffCachedNameOnlyRenameACMR(t *testing.T) {
	dir := t.TempDir()
	hostGit(t, dir, "init", "-q")
	hostGit(t, dir, "config", "user.email", "test@example.com")
	hostGit(t, dir, "config", "user.name", "Test")
	orig := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(orig, []byte("line 1\nline 2\nline 3\nline 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	hostGit(t, dir, "add", "a.txt")
	hostGit(t, dir, "commit", "-qm", "init")
	hostGit(t, dir, "mv", "a.txt", "c.txt")

	ctx := context.Background()
	want := hostGit(t, dir, "diff", "--cached", "--name-only", "--diff-filter=ACMR")
	got, err := Exec(ctx, dir, []string{"diff", "--cached", "--name-only", "--diff-filter=ACMR"})
	if err != nil {
		t.Fatalf("native diff --cached --name-only --diff-filter=ACMR: %v", err)
	}
	if got.Stdout != want {
		t.Fatalf("stdout = %q, want %q", got.Stdout, want)
	}

	// Filter that distinguishes A from R must still delegate to host git.
	_, err = Exec(ctx, dir, []string{"diff", "--cached", "--name-only", "--diff-filter=A"})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff --cached --name-only --diff-filter=A: want ErrUnsupported wrap, got %v", err)
	}

	if _, err := ExecOrExternal(ctx, dir, []string{"diff", "--cached", "--name-only", "--diff-filter=A"}, false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("implicit diff fallback: %v", err)
	}

	// ExecOrExternal must serve the fallback transparently with --external=true.
	wantA := hostGit(t, dir, "diff", "--cached", "--name-only", "--diff-filter=A")
	gotA, err := ExecOrExternal(ctx, dir, []string{"diff", "--cached", "--name-only", "--diff-filter=A"}, true)
	if err != nil {
		t.Fatalf("ExecOrExternal diff --cached --name-only --diff-filter=A: %v", err)
	}
	if gotA.Stdout != wantA {
		t.Fatalf("ExecOrExternal stdout = %q, want %q", gotA.Stdout, wantA)
	}
}
