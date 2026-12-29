package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastPatch(t *testing.T) {
	for _, stamp := range []string{"1970-01-01 05:30:00.000000000 +0530", "1969-12-31 17:00:00 -07:00", "1970-01-01 00:00:00 +0000"} {
		d := setupTestRepo(t)
		p := "--- hello.txt\t2024-03-02 10:00:00 +0000\n+++ hello.txt\t" + stamp + "\n@@ -1 +0,0 @@\n-hello world\n"
		r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(p)), d, []string{"apply", "--index", "-p0"})
		if _, err := os.Stat(filepath.Join(d, "hello.txt")); e != nil || r.ExitCode != 0 || !os.IsNotExist(err) || runHostApply(t, d, "ls-files") != "" {
			t.Errorf("%s: %v %v stat=%v", stamp, r, e, err)
		}
	}
	for _, p := range []string{"diff --git a/item b/item\nnew file mode 100644\n--- /dev/null\n+++ b/other\n@@ -0,0 +1 @@\n+added\n", "--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n hello world\n"} {
		d := setupTestRepo(t)
		r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(p)), d, []string{"apply", "--stat"})
		if e == nil && r.ExitCode == 0 {
			t.Errorf("accepted %q", p)
		}
	}
}

func TestApplyDefaultNames(t *testing.T) {
	d := setupTestRepo(t)
	apply := func(p, strip string) (*ExecResult, error) {
		return Exec(WithCommandInput(t.Context(), strings.NewReader(p)), d, []string{"apply", strip})
	}
	for _, names := range []string{"a/first b/second", "a/first", "a/first b/first"} {
		p := "diff --git " + names + "\n--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-hello world\n+changed\n"
		lastWrite(t, d, "hello.txt", "hello world\n")
		r, e := apply(p, "-p1")
		if b, err := os.ReadFile(filepath.Join(d, "hello.txt")); e != nil || r.ExitCode != 0 || err != nil || string(b) != "changed\n" {
			t.Errorf("%s: %v %v got %q %v", names, r, e, b, err)
		}
	}
	p := "Index: Makefile\n========\ndiff --git a/branches/Makefile\ndeleted file mode 100644\n--- a/branches/Makefile\t(revision 13)\n+++ /dev/null\t(nonexistent)\n@@ +1 0,0 @@\n-\n"
	lastWrite(t, d, "Makefile", "")
	r, e := apply(p, "-p2")
	if _, err := os.Stat(filepath.Join(d, "Makefile")); e != nil || r.ExitCode != 0 || !os.IsNotExist(err) {
		t.Errorf("deletion: %v %v stat=%v", r, e, err)
	}
	lastWrite(t, d, "Makefile", "keep\n")
	r, e = apply(p, "-p2")
	if b, err := os.ReadFile(filepath.Join(d, "Makefile")); e == nil && r.ExitCode == 0 || err != nil || string(b) != "keep\n" {
		t.Errorf("nonempty deletion: %v %v got %q %v", r, e, b, err)
	}
	for _, header := range []string{
		"rename from hello.txt\nrename to moved\n--- a/other\n+++ b/moved\n",
		"copy from hello.txt\ncopy to moved\n--- a/hello.txt\n+++ b/other\n",
		"old mode 100644\nnew mode 100755\n",
		"deleted file mode 100644\n--- a/hello.txt\n+++ b/moved\n",
	} {
		r, e := apply("diff --git a/hello.txt b/moved\n"+header, "-p1")
		if e == nil && r.ExitCode == 0 {
			t.Errorf("accepted %q", header)
		}
	}
}
