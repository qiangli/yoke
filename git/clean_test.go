package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// clean deletes what real git deletes and says the same: never an ignored
// file, a repository inside a folder, or anything above the current folder.
func TestCleanMatchesHostGit(t *testing.T) {
	needHostGit(t)
	repo := func(t *testing.T) string {
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, ".gitignore", ".env\nbuild/\n")
		write(t, dir, "f", "one\n")
		write(t, dir, "d/f", "one\n")
		write(t, dir, "d/deep/f", "one\n")
		hostGit(t, dir, "add", ".")
		hostGit(t, dir, "commit", "-qm", "one")
		for _, name := range []string{
			"new", "d/new", "d/s/new", "d/deep/new", // beside tracked files
			"x/new", "x/y/new", "x/y/z/.env", "x/.env", // ignored files in a new folder
			"all/new", "all/deep/new", // nothing to keep
			".env", "build/out", "d/build/out", "only/build/out", "only/.env",
			"r/new", "r/a space",
		} {
			write(t, dir, name, "work\n")
		}
		for _, nested := range []string{"r/nested", "nested", "d/nested"} {
			hostGit(t, dir, "init", "-q", nested)
			write(t, dir, nested+"/new", "work\n")
		}
		if err := os.MkdirAll(filepath.Join(dir, "empty", "deep"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for _, line := range []string{
		"clean -n", "clean -f", "clean -nd", "clean -fd", "clean -fdq", "clean -f -d", "clean",
		"clean -fd x", "clean -f x", "clean -f x/y", "clean -f d", "clean -fd -- new d/new", "clean -fd all/deep", "clean -f f", "clean -f .env", "clean -fd nope",
		"clean -fd .", "clean -f nested", "clean -fd r",
	} {
		for _, from := range []string{".", "d", "x"} {
			t.Run(line+" in "+from, func(t *testing.T) {
				ours, theirs := repo(t), repo(t)
				args := strings.Fields(line)
				res, err := Exec(context.Background(), filepath.Join(ours, from), args)
				if err != nil {
					t.Fatal(err)
				}
				out, _, code := hostGitCode(t, filepath.Join(theirs, from), args...)
				if res.ExitCode != code {
					t.Errorf("exit %d (%s), git %d", res.ExitCode, res.Stderr, code)
				}
				if got, want := treeOf(t, ours), treeOf(t, theirs); got != want {
					t.Errorf("files are:\n%s\ngit leaves:\n%s", got, want)
				}
				// Git names what it removes in the order the file system lists it.
				sorted := func(s string) string {
					lines := strings.Split(s, "\n")
					slices.Sort(lines)
					return strings.Join(lines, "\n")
				}
				if sorted(res.Stdout) != sorted(out) {
					t.Errorf("output is:\n%s\ngit says:\n%s", res.Stdout, out)
				}
			})
		}
	}
}
