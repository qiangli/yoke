package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A miscounted patch is refused whole, and the text of mails is never a patch.
func TestApplyReaderText(t *testing.T) {
	host, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git to compare with")
	}
	lines := func(changed map[int]string) string {
		var b strings.Builder
		for i := 1; i <= 30; i++ {
			if s, ok := changed[i]; ok {
				b.WriteString(s + "\n")
			} else {
				b.WriteString("line " + string(rune('A'+i%26)) + "\n")
			}
		}
		return b.String()
	}
	hunks := func(extra string) string {
		return "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -2,3 +2,3 @@\n line C\n-line D\n+THREE\n line E\n" + extra +
			"@@ -24,3 +24,3 @@\n line Y\n-line Z\n+TF\n line A\n"
	}
	rename := "diff --git a/k b/k5\nsimilarity index 100%\nrename from k\nrename to k5\n-- \n2.50\n\nFrom x\nSubject: two\n\n"
	last := "\n---\n a | 2 +-\n\ndiff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -2,3 +2,3 @@\n line C\n-line D\n+THREE\n line E\n-- \n2.50\n\n"
	for name, patch := range map[string]string{
		"plain":                      hunks(""),
		"extra added line":           hunks("+EXTRA\n"),
		"extra context line":         hunks(" EXTRA\n"),
		"extra removed line":         hunks("-line F\n"),
		"blank line":                 hunks("\n"),
		"no header":                  "@@ -1 +1 @@\n-line B\n+x\n",
		"extra line at the end":      hunks("") + "+EXTRA\n",
		"mail":                       rename + "text" + last,
		"mail that names a rename":   rename + "rename from a\nrename to z" + last,
		"mail with header words":     rename + "--- a note\nindex 123..456\nnew file mode 100644" + last,
		"mail with two header lines": rename + "--- a/b\n+++ b/b" + last,
		"mail with @@":               rename + "@@ see here" + last,
		"mail with a hunk":           rename + "@@ -1,2 +1,2 @@" + last,
	} {
		for _, flags := range [][]string{nil, {"--index"}, {"--cached"}, {"--check"}} {
			t.Run(name+strings.Join(flags, ""), func(t *testing.T) {
				var got [2]string
				for n := range got {
					dir := t.TempDir()
					must := func(args ...string) string {
						c := exec.Command(host, args...)
						c.Dir = dir
						c.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
						out, err := c.CombinedOutput()
						if err != nil {
							t.Fatalf("git %v: %v %s", args, err, out)
						}
						return string(out)
					}
					must("init", "-q")
					for file, text := range map[string]string{"a": lines(nil), "k": "k\n"} {
						if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					must("add", ".")
					must("commit", "-qm", "one")
					p := filepath.Join(t.TempDir(), "p")
					if err := os.WriteFile(p, []byte(patch), 0o644); err != nil {
						t.Fatal(err)
					}
					args := append(append([]string{"apply"}, flags...), p)
					ok := false
					if n == 0 {
						c := exec.Command(host, args...)
						c.Dir = dir
						ok = c.Run() == nil
					} else {
						r, err := Exec(t.Context(), dir, args)
						ok = err == nil && r.ExitCode == 0
					}
					got[n] = must("status", "--porcelain") + must("diff") + must("diff", "--cached")
					if ok {
						got[n] += "ok"
					}
				}
				if got[0] != got[1] {
					t.Errorf("git:\n%s\nbashy:\n%s", got[0], got[1])
				}
			})
		}
	}
}
