package git

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyRoundTwo(t *testing.T) {
	header := "--- a/f\n+++ b/f\n"
	for _, tc := range []struct{ name, source, patch string }{
		{"header", "-- old\n", header + "@@ -1 +1 @@\n--- old\n+new\n"},
		{"short", "a\n", header + "@@ -1,2 +1 @@\n-a\n+b\n"},
		{"blank", "a\n\n", header + "@@ -1,2 +1,2 @@\n-a\n+b\n\n"},
		{"copy", "a\n", "diff --git a/f b/g\nsimilarity index 100%\ncopy from f\ncopy to g\n"},
		{"occupied", "a\n", "diff --git a/f b/sub/g\nsimilarity index 100%\nrename from f\nrename to sub/g\n"},
		{"end", "a\nb\nc\n", header + "@@ -1,2 +1 @@\n a\n-b\n"},
		{"no-last-newline", "new", header + "@@ -1 +1 @@\n-old\n+new\n\\ No newline at end of file\n"},
		{"mail", "a\n", "From test@example.invalid Tue Dec 01 00:00:00 2026\nSubject: [PATCH] edit\n\n---\n f | 2 +-\n\ndiff --git a/f b/f\n" + header + "@@ -1 +1 @@\n-a\n+b\n-- \n2.50.0\n"},
		{"offset", "a\nb\nc\nd\n", header + "@@ -2,2 +2,2 @@\n c\n-d\n+D\n"},
		{"twice", "a\n", header + "@@ -1 +1 @@\n-a\n+b\n" + header + "@@ -1 +1 @@\n-b\n+c\n"},
		{"subfolder", "a\n", "diff --git a/sub/g b/sub/g\n--- a/sub/g\n+++ b/sub/g\n@@ -1 +1 @@\n-occupied\n+changed\n"},
		{"quoted", "a\n", "diff --git a/f \"b/caf\\303\\251\"\nsimilarity index 100%\nrename from f\nrename to \"caf\\303\\251\"\n"},
	} {
		for _, opt := range []string{"", "--index", "--cached", "--check", "-R", "sub"} {
			t.Run(tc.name+"/"+opt, func(t *testing.T) {
				results := []string{}
				for _, host := range []bool{true, false} {
					d := t.TempDir()
					runHostApply(t, d, "init", "-q")
					if err := os.Mkdir(filepath.Join(d, "sub"), 0755); err != nil {
						t.Fatal(err)
					}
					for n, s := range map[string]string{"f": tc.source, "sub/g": "occupied\n"} {
						if err := os.WriteFile(filepath.Join(d, n), []byte(s), 0644); err != nil {
							t.Fatal(err)
						}
					}
					runHostApply(t, d, "add", ".")
					cwd := d
					args := []string{"apply"}
					if opt == "sub" {
						cwd = filepath.Join(d, "sub")
					} else if opt != "" {
						args = append(args, opt)
					}
					args = append(args, "-")
					rc := 0
					msg := ""
					if host {
						c := exec.Command("/usr/bin/git", args...)
						c.Dir = cwd
						c.Stdin = strings.NewReader(tc.patch)
						b, e := c.CombinedOutput()
						msg = string(b)
						if e != nil {
							rc = c.ProcessState.ExitCode()
						}
					} else {
						r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(tc.patch)), cwd, args)
						if e != nil {
							t.Fatal(e)
						}
						msg = r.Stderr
						rc = r.ExitCode
					}
					snapshot := ""
					walkErr := filepath.WalkDir(d, func(p string, e os.DirEntry, err error) error {
						if err != nil {
							return err
						}
						if e.Name() == ".git" {
							return filepath.SkipDir
						}
						if !e.IsDir() {
							b, err := os.ReadFile(p)
							if err != nil {
								return err
							}
							snapshot += fmt.Sprintf("%q=%q ", strings.TrimPrefix(p, d), b)
						}
						return nil
					})
					if walkErr != nil {
						t.Fatal(walkErr)
					}
					results = append(results, fmt.Sprint(rc, " ", strings.Split(msg, "\n")[0], " ", snapshot, runHostApply(t, d, "ls-files", "--stage"), runHostApply(t, d, "status", "--porcelain")))
				}
				if results[0] != results[1] {
					t.Errorf("git %q, native %q", results[0], results[1])
				}
			})
		}
	}
}

func TestApplyIndexPathSwap(t *testing.T) {
	for _, flag := range []string{"--index", "--cached"} {
		for _, target := range []string{"f/g", "sub"} {
			t.Run(flag+"/"+target, func(t *testing.T) {
				dir := t.TempDir()
				runHostApply(t, dir, "init", "-q")
				source := "f"
				if target == "sub" {
					source = "sub/g"
					if err := os.Mkdir(filepath.Join(dir, "sub"), 0755); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(dir, source), []byte("old\n"), 0644); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, dir, "add", ".")
				before := runHostApply(t, dir, "ls-files", "-s")
				creation := fmt.Sprintf("diff --git a/%[1]s b/%[1]s\nnew file mode 100644\n--- /dev/null\n+++ b/%[1]s\n@@ -0,0 +1 @@\n+new\n", target)
				deletion := fmt.Sprintf("diff --git a/%[1]s b/%[1]s\ndeleted file mode 100644\n--- a/%[1]s\n+++ /dev/null\n@@ -1 +0,0 @@\n-old\n", source)
				apply := func(p string) *ExecResult {
					r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(p)), dir, []string{"apply", flag, "-"})
					if e != nil {
						t.Fatal(e)
					}
					return r
				}
				if r := apply(creation); r.ExitCode != 128 {
					t.Fatalf("collision: %+v", r)
				}
				if got := runHostApply(t, dir, "ls-files", "-s"); got != before {
					t.Fatalf("index changed: %s", got)
				}
				if r := apply(creation + deletion); r.ExitCode != 0 {
					t.Fatalf("swap: %+v", r)
				}
				if got := runHostApply(t, dir, "ls-files"); got != target+"\n" {
					t.Fatal(got)
				}
				if got := runHostApply(t, dir, "show", ":"+target); got != "new\n" {
					t.Fatal(got)
				}
				file, want := source, "old\n"
				if flag == "--index" {
					file, want = target, "new\n"
				}
				if b, e := os.ReadFile(filepath.Join(dir, file)); e != nil || string(b) != want {
					t.Fatalf("worktree %s: %q %v", file, b, e)
				}
			})
		}
	}
}

func TestApplyConflictAndGitlink(t *testing.T) {
	for _, flag := range []string{"--cached", "--index"} {
		for _, conflict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conflict=%v", flag, conflict), func(t *testing.T) {
				d := t.TempDir()
				runHostApply(t, d, "init", "-q")
				if err := os.WriteFile(filepath.Join(d, "f"), []byte("a\n"), 0644); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, d, "add", "f")
				hash := strings.TrimSpace(runHostApply(t, d, "rev-parse", ":f"))
				var patch string
				want := 128
				if conflict {
					runHostApply(t, d, "update-index", "--force-remove", "f")
					cmd := exec.Command("/usr/bin/git", "update-index", "--index-info")
					cmd.Dir = d
					cmd.Stdin = strings.NewReader("100644 " + hash + " 2\tf\n")
					if b, e := cmd.CombinedOutput(); e != nil {
						t.Fatalf("%v %s", e, b)
					}
					patch = "--- a/f\n+++ b/f\n@@ -1 +1 @@\n-a\n+b\n"
					want = 1
				} else {
					runHostApply(t, d, "update-index", "--add", "--cacheinfo", "160000,"+hash+",module")
					patch = "diff --git a/module/f b/module/f\nnew file mode 100644\n--- /dev/null\n+++ b/module/f\n@@ -0,0 +1 @@\n+new\n"
				}
				before := runHostApply(t, d, "ls-files", "--stage")
				r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(patch)), d, []string{"apply", flag})
				if e != nil || r.ExitCode != want {
					t.Fatalf("got %+v %v, want %d", r, e, want)
				}
				if after := runHostApply(t, d, "ls-files", "--stage"); before != after {
					t.Fatal(after)
				}
			})
		}
	}
}

func TestApplyTruncatedSecondSection(t *testing.T) {
	dir := t.TempDir()
	runHostApply(t, dir, "init", "-q")
	patch := "diff --git a/first b/first\nnew file mode 100644\n--- /dev/null\n+++ b/first\n@@ -0,0 +1 @@\n+new\ndiff --git a/cut b/cut\n--- a/cut\n+++ b/cut\n"
	r, e := Exec(WithCommandInput(t.Context(), strings.NewReader(patch)), dir, []string{"apply", "--index"})
	if e != nil || r.ExitCode != 128 || r.Stderr != "error: corrupt patch at line 10\n" {
		t.Fatalf("%+v %v", r, e)
	}
	if _, e := os.Lstat(filepath.Join(dir, "first")); !os.IsNotExist(e) {
		t.Fatalf("first file: %v", e)
	}
	if s := runHostApply(t, dir, "ls-files"); s != "" {
		t.Fatal(s)
	}
}
