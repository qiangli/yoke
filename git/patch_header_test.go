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
