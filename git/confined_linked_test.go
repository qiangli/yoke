//go:build unix

package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tracked file whose folder was replaced by a link to a folder outside the
// workspace is a missing file to a confined read: the patch says deleted,
// and the summaries must say the same instead of counting the outside file.
func TestConfinedStatLinkedFolder(t *testing.T) {
	ws, elsewhere := t.TempDir(), t.TempDir()
	repo := filepath.Join(ws, "repo")
	seedRepo(t, repo)
	commitFiles(t, repo, map[string]string{"d/f.txt": "one\ntwo\n", "l/in.txt": "a\nb\n", "keep.txt": "k\n"}, "files")
	outside := strings.Repeat("OUTSIDE-MARKER\n", 37)
	for _, name := range []string{"f.txt", "target.txt"} {
		if err := os.WriteFile(filepath.Join(elsewhere, name), []byte(outside), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(repo, "d")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(repo, "d")); err != nil {
		t.Fatal(err)
	}
	// A folder linked to another folder inside stays what it was.
	if err := os.Mkdir(filepath.Join(ws, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "inside", "in.txt"), []byte("a\nb\nc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, "l")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(ws, "inside"), filepath.Join(repo, "l")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "keep.txt"), []byte("k\nmore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gitConfinedEnv, ws)
	for path, inside := range map[string]bool{"d/f.txt": false, "l/in.txt": true, "keep.txt": true, "gone/x": false} {
		if confinedWorkFile(filepath.Join(repo, path)) != inside {
			t.Errorf("confinedWorkFile(%s) = %v", path, !inside)
		}
	}
	for _, args := range [][]string{
		{"diff", "--stat"}, {"diff", "--numstat"}, {"diff", "--shortstat"}, {"diff", "--stat", "--", "d/f.txt"},
		{"diff", "HEAD", "--stat"}, {"diff", "HEAD", "--numstat"}, {"diff", "HEAD"}, {"diff"}, {"diff", "--name-status"},
	} {
		res := runRead(t, repo, args...)
		if res == nil {
			continue // declined is not a read
		}
		form := strings.Join(args, " ")
		if strings.Contains(res.Stdout, "OUTSIDE-MARKER") {
			t.Errorf("%s shows the outside file:\n%s", form, res.Stdout)
		}
		for _, counted := range []string{"| 37", "| 35", "| 39", "37 insertions", "37\t"} { // 37 lines outside, 2 inside
			if strings.Contains(res.Stdout, counted) {
				t.Errorf("%s counts the outside file:\n%s", form, res.Stdout)
			}
		}
		if res.ExitCode != 0 || !strings.Contains(res.Stdout, "keep.txt") && len(args) < 4 && args[1] != "--shortstat" {
			t.Errorf("%s lost the ordinary change:\n%s", form, res.Stdout)
		}
		t.Logf("%s:\n%s", form, res.Stdout+res.Stderr)
	}
}

// A tracked link is compared as a link: its text, never the file it names.
func TestConfinedStatLinkedFile(t *testing.T) {
	ws, elsewhere := t.TempDir(), t.TempDir()
	repo := filepath.Join(ws, "repo")
	seedRepo(t, repo)
	if err := os.WriteFile(filepath.Join(elsewhere, "target.txt"), []byte(strings.Repeat("OUTSIDE-MARKER\n", 37)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("docs/plan.md", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(t.Context(), repo, []string{"add", "link"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Exec(t.Context(), repo, []string{"commit", "-m", "link"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(elsewhere, "target.txt"), filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	t.Setenv(gitConfinedEnv, ws)
	for _, args := range [][]string{{"diff", "--stat"}, {"diff", "--numstat"}, {"diff", "HEAD", "--stat"}, {"diff"}, {"diff", "HEAD", "--numstat"}} {
		res := runRead(t, repo, args...)
		if res == nil {
			continue
		}
		if strings.Contains(res.Stdout, "OUTSIDE-MARKER") || strings.Contains(res.Stdout, "| 38") || strings.Contains(res.Stdout, "37 insertions") {
			t.Errorf("%v reads the file the link names:\n%s", args, res.Stdout)
		}
		t.Logf("%v:\n%s", args, res.Stdout+res.Stderr)
	}
}
