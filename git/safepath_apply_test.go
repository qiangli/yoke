package git

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// apply refuses the whole patch before its first write.
func TestApplyRefusesUnsafePaths(t *testing.T) {
	needHostGit(t)
	const ok = "diff --git a/ok b/ok\nnew file mode 100644\n--- /dev/null\n+++ b/ok\n@@ -0,0 +1 @@\n+ok\n"
	add := func(p string) string {
		return "diff --git a/" + p + " b/" + p + "\nnew file mode 100644\n--- /dev/null\n+++ b/" + p + "\n@@ -0,0 +1 @@\n+added\n"
	}
	edit := func(p string) string {
		return "diff --git a/" + p + " b/" + p + "\n--- a/" + p + "\n+++ b/" + p + "\n@@ -1 +1 @@\n-mine\n+added\n"
	}
	for _, tc := range []struct{ name, patch string }{
		{"new ../added", add("../added")},
		{"new .git/x", add(".git/x")},
		{"new .GIT/x", add(".GIT/x")},
		{"new sub/../../added", add("sub/../../added")},
		{"edit ../outside/kept", edit("../outside/kept")},
		{"delete ../outside/kept", "diff --git a/../outside/kept b/../outside/kept\ndeleted file mode 100644\n--- a/../outside/kept\n+++ /dev/null\n@@ -1 +0,0 @@\n-mine\n"},
		{"rename to .git/x", "diff --git a/f b/.git/x\nsimilarity index 100%\nrename from a/f\nrename to b/.git/x\n--- a/f\n+++ b/.git/x\n"},
		{"rename from ../outside/kept", "diff --git a/../outside/kept b/g\nrename from a/../outside/kept\nrename to b/g\n--- a/../outside/kept\n+++ b/g\n"},
		{"copy to ../added", "diff --git a/f b/../added\nsimilarity index 100%\ncopy from f\ncopy to ../added\n--- a/f\n+++ b/../added\n@@ -1 +1 @@\n-one\n+added\n"},
		{"new file below a link", add("link/added")},
		{"edit through a link", edit("kept")},
		{"edit below a link", edit("link/kept")},
		{"delete below a link", "diff --git a/link/kept b/link/kept\ndeleted file mode 100644\n--- a/link/kept\n+++ /dev/null\n@@ -1 +0,0 @@\n-mine\n"},
		{"below a link the patch makes", "diff --git a/l b/l\nnew file mode 120000\n--- /dev/null\n+++ b/l\n@@ -0,0 +1 @@\n+../outside\n\\ No newline at end of file\n" + add("l/added")},
		{"below a file the patch makes", add("n") + add("n/added")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.Contains(tc.name, "link") {
				t.Skip("needs symlinks")
			}
			top, repo := unsafeRepo(t, nil)
			if runtime.GOOS != "windows" {
				symlinkTo(t, "../outside", filepath.Join(repo, "link"))
				symlinkTo(t, "../outside/kept", filepath.Join(repo, "kept"))
			}
			// The first file must not be written either.
			if err := os.WriteFile(filepath.Join(repo, "p.diff"), []byte(ok+tc.patch), 0o644); err != nil {
				t.Fatal(err)
			}
			before := wholeState(t, top)
			for _, args := range [][]string{{"apply", "--check", "p.diff"}, {"apply", "p.diff"}, {"apply", "--index", "p.diff"}, {"apply", "--cached", "p.diff"}} {
				res, err := Exec(t.Context(), repo, args)
				if err != nil || res.ExitCode == 0 || !strings.Contains(res.Stderr, "invalid path") {
					t.Errorf("%v: got %+v, %v, want a refusal naming the path", args, res, err)
				}
				if after := wholeState(t, top); after != before {
					t.Fatalf("%v changed something:\n--- before\n%s\n--- after\n%s", args, before, after)
				}
			}
		})
	}
}

// An edit keeps the file's exec bit, and a path may move into another's place.
func TestApplyReplacesFiles(t *testing.T) {
	needHostGit(t)
	_, repo := unsafeRepo(t, nil)
	write(t, repo, "x.sh", "one\n")
	if err := os.Chmod(filepath.Join(repo, "x.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostGit(t, repo, "add", "x.sh")
	hostGit(t, repo, "commit", "-qm", "x")
	write(t, repo, "p.diff", "diff --git a/f/g b/f/g\nnew file mode 100644\n--- /dev/null\n+++ b/f/g\n@@ -0,0 +1 @@\n+new\n"+
		"diff --git a/f b/f\ndeleted file mode 100644\n--- a/f\n+++ /dev/null\n@@ -1 +0,0 @@\n-one\n"+
		"diff --git a/x.sh b/x.sh\n--- a/x.sh\n+++ b/x.sh\n@@ -1 +1 @@\n-one\n+two\n")
	host := t.TempDir()
	if err := os.CopyFS(host, os.DirFS(repo)); err != nil {
		t.Fatal(err)
	}
	hostGit(t, host, "apply", "p.diff")
	if res, err := Exec(t.Context(), repo, []string{"apply", "p.diff"}); err != nil || res.ExitCode != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	if got, want := checkoutState(t, repo), checkoutState(t, host); got != want {
		t.Errorf("left:\n%s\n--- host git:\n%s", got, want)
	}
}

// A patch about a tracked symlink is host git's work, not an unsafe path.
func TestApplyLeavesSymlinkPatchesToHostGit(t *testing.T) {
	needHostGit(t)
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	_, repo := unsafeRepo(t, nil)
	symlinkTo(t, "f", filepath.Join(repo, "l"))
	hostGit(t, repo, "add", "l")
	hostGit(t, repo, "commit", "-qm", "l")
	write(t, repo, "p.diff", hostGit(t, repo, "diff", "HEAD", "HEAD~1"))
	before := checkoutState(t, repo)
	if _, err := Exec(t.Context(), repo, []string{"apply", "p.diff"}); !errors.Is(err, ErrUnsupported) {
		t.Errorf("err = %v, want ErrUnsupported", err)
	}
	if after := checkoutState(t, repo); after != before {
		t.Errorf("changed:\n%s\n--- before\n%s", after, before)
	}
}
