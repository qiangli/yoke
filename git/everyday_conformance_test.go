package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestEverydayDiffRenamesConfig(t *testing.T) {
	needHostGitBinary(t)
	for _, pair := range [][2]string{
		{"GIT_CONFIG_GLOBAL", os.DevNull},
		{"GIT_CONFIG_NOSYSTEM", "1"},
		{"GIT_AUTHOR_NAME", "Test"},
		{"GIT_AUTHOR_EMAIL", "test@example.invalid"},
		{"GIT_COMMITTER_NAME", "Test"},
		{"GIT_COMMITTER_EMAIL", "test@example.invalid"},
		{"GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z"},
		{"GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z"},
	} {
		t.Setenv(pair[0], pair[1])
	}

	dir := t.TempDir()
	hostGit(t, dir, "init", "-q", "-b", "main")
	tenLines := func(prefix string) string {
		var s string
		for i := 0; i < 10; i++ {
			s += prefix + " line " + string(rune('0'+i)) + "\n"
		}
		return s
	}
	write(t, dir, "in_place/note.txt", tenLines("keep"))
	write(t, dir, "old_dir/exact.txt", tenLines("exact"))
	write(t, dir, "old_dir/edited.txt", tenLines("edited"))
	write(t, dir, "shared/source.txt", tenLines("shared"))
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-q", "-m", "base")

	write(t, dir, "in_place/note.txt", "changed first\n"+tenLines("keep")[len("keep line 0\n"):])
	if err := os.RemoveAll(filepath.Join(dir, "old_dir")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "new_dir/exact.txt", tenLines("exact"))
	write(t, dir, "new_dir/edited.txt", "edited top\n"+tenLines("edited")[len("edited line 0\n"):])
	write(t, dir, "shared/source.txt", tenLines("shared")+"extra\n")
	write(t, dir, "copied/target.txt", tenLines("shared"))
	hostGit(t, dir, "add", "-A")
	hostGit(t, dir, "commit", "-q", "-m", "second")

	compare := func(args ...string) {
		t.Helper()
		res, err := Exec(context.Background(), dir, args)
		if err != nil {
			t.Fatalf("Exec(%v): unexpected err=%v", args, err)
		}
		wantOut, wantErr, wantCode := hostGitCode(t, dir, args...)
		if res.ExitCode != wantCode || res.Stdout != wantOut || res.Stderr != wantErr {
			t.Fatalf("Exec(%v):\ngot  code=%d stdout=%q stderr=%q\nwant code=%d stdout=%q stderr=%q",
				args, res.ExitCode, res.Stdout, res.Stderr, wantCode, wantOut, wantErr)
		}
	}

	hostGit(t, dir, "config", "diff.renames", "false")
	compare("diff", "--numstat", "HEAD^..HEAD")
	compare("diff", "--stat", "HEAD^..HEAD")
	compare("diff", "--name-status", "HEAD^..HEAD")
	compare("diff", "HEAD^..HEAD")
	compare("diff", "--numstat", "-M", "HEAD^..HEAD")
	compare("diff", "--numstat", "--find-renames", "HEAD^..HEAD")
	compare("-c", "diff.renames=true", "diff", "--numstat", "HEAD^..HEAD")

	if _, err := Exec(context.Background(), dir, []string{"diff", "--numstat", "-C", "-C", "HEAD^..HEAD"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff -C -C: got err=%v, want ErrUnsupported", err)
	}

	// diff.renames=copies requires copy detection unless overridden by --no-renames or -M.
	if _, err := Exec(context.Background(), dir, []string{"-c", "diff.renames=copies", "diff", "--numstat", "HEAD^..HEAD"}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("diff.renames=copies: got err=%v, want ErrUnsupported", err)
	}
	compare("-c", "diff.renames=copies", "diff", "--numstat", "--no-renames", "HEAD^..HEAD")
	compare("-c", "diff.renames=copies", "diff", "--numstat", "-M", "HEAD^..HEAD")
	compare("-c", "diff.renames=invalid", "diff", "--numstat", "HEAD^..HEAD")
}
