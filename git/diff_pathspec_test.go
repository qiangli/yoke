package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A diff limited to a path prints what host git prints, or declines. It never
// answers "no differences" because it did not understand the path. The same
// holds for a gitattributes file that merely mentions the word diff.
func TestNativeDiffPathsAndAttributesMatchHostGit(t *testing.T) {
	host, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs a host git")
	}
	attributes := []struct {
		name, text string
		declines   bool // for a patch of file a, or the whole repository
	}{
		{"none", "", false},
		{"comment", "# makes every line differ, binary too\n", false},
		{"other files", "*.wav binary\nsub/*.diff -whitespace\n/docs/*.txt -diff\n", false},
		{"a driver for it", "a diff=go\n", true},
		{"a pattern that covers it", "* -diff\n", true},
		{"quoted pattern", "\"a\" binary\n", true},
	}
	forms := [][]string{{}, {"--stat"}, {"--name-only"}, {"--quiet"}, {"--check"}, {"--cached"}, {"--cached", "--stat"}, {"--cached", "--name-only"}, {"--cached", "--quiet"}}
	specs := [][]string{nil, {"."}, {"./"}, {"a"}, {"./a"}, {"sub"}, {"sub/"}, {"sub", "a"}, {"sub/deep/c"}, {"su"}, {"same"}, {"gone"}, {".."}, {"../a"}, {"b"}, {"deep"}, {"*.x"}, {":/"}, {"a/"}}
	for _, at := range attributes {
		t.Run(at.name, func(t *testing.T) {
			repo := t.TempDir()
			git := func(dir string, args ...string) (string, int) {
				cmd := exec.Command(host, args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
				out, err := cmd.Output()
				if _, ok := err.(*exec.ExitError); err != nil && !ok {
					t.Fatal(err)
				}
				return string(out), cmd.ProcessState.ExitCode()
			}
			write := func(name, text string) {
				full := filepath.Join(repo, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			git(repo, "init", "-q")
			for _, f := range []string{"a", "sub/b", "sub/deep/c", "sub2/d", "same", "gone"} {
				write(f, "one\n")
			}
			write(".gitattributes", at.text)
			git(repo, "add", ".")
			git(repo, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-qm", "x")
			for _, f := range []string{"a", "sub/b", "sub/deep/c", "sub2/d"} {
				write(f, "one\ntwo\n")
			}
			git(repo, "add", "a", "sub")
			for _, f := range []string{"a", "sub/b", "sub/deep/c"} {
				write(f, "one\ntwo\nthree\n")
			}
			if err := os.Remove(filepath.Join(repo, "gone")); err != nil {
				t.Fatal(err)
			}
			served := 0
			for _, cwd := range []string{"", "sub"} {
				for _, form := range forms {
					for _, spec := range specs {
						args := append([]string(nil), form...)
						if spec != nil {
							args = append(append(args, "--"), spec...)
						}
						dir := filepath.Join(repo, cwd)
						want, code := git(dir, append([]string{"diff"}, args...)...)
						got, err := nativeDiff(t.Context(), dir, args)
						if err != nil {
							continue // declined, loudly
						}
						served++
						if got.Stdout != want || got.ExitCode != code {
							t.Errorf("in %q: git diff %s\ngot  %d %q\nwant %d %q", cwd, strings.Join(args, " "), got.ExitCode, got.Stdout, code, want)
						}
					}
				}
			}
			_, err := nativeDiff(t.Context(), repo, nil)
			if declined := err != nil; declined != at.declines {
				t.Errorf("git diff declined: %v, want %v", declined, at.declines)
			}
			for _, spec := range []string{".", "a", "sub"} {
				if _, err := nativeDiff(t.Context(), repo, []string{"--quiet", "--", spec}); err != nil {
					t.Errorf("git diff --quiet -- %s: %v", spec, err)
				}
			}
			t.Logf("%d forms served, equal to host git", served)
		})
	}
}
