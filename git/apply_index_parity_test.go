package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The host comparison checks the public result and both copies of each file.
func TestApplyIndexParity(t *testing.T) {
	for _, tc := range []struct {
		name, option, work string
	}{
		{"index", "--index", "old\n"},
		{"cached", "--cached", "old\n"},
		{"check", "--check", "old\n"},
		{"check-cached", "--check --cached", "old\n"},
		{"check-index", "--check --index", "old\n"},
		{"dirty-index", "--index", "someone else\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeRepo := func() string {
				d := t.TempDir()
				runHostApply(t, d, "init", "-q")
				runHostApply(t, d, "config", "core.autocrlf", "false")
				if err := os.WriteFile(filepath.Join(d, "f"), []byte("old\n"), 0644); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, d, "add", "f")
				// Rewriting the same text would only move the file's time. The host
				// git then refuses if a second passed; ours compares the content.
				if tc.work != "old\n" {
					if err := os.WriteFile(filepath.Join(d, "f"), []byte(tc.work), 0644); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(filepath.Join(d, "p"), []byte("diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-old\n+new\n"), 0644); err != nil {
					t.Fatal(err)
				}
				return d
			}
			host, ours := makeRepo(), makeRepo()
			args := append(strings.Fields(tc.option), "p")
			c := exec.Command(realGitBin(t), append([]string{"apply"}, args...)...)
			c.Dir = host
			hostMessage, hostErr := c.CombinedOutput()
			hostRC := 0
			if hostErr != nil {
				hostRC = parityGitExitCode(t, hostErr)
			}
			res, err := Exec(t.Context(), ours, append([]string{"apply"}, args...))
			if err != nil {
				t.Fatalf("native error: %v", err)
			}
			if res.ExitCode != hostRC {
				t.Errorf("rc = %d, want %d", res.ExitCode, hostRC)
			}
			first := func(s string) string { return strings.SplitN(s, "\n", 2)[0] }
			if first(res.Stderr) != first(string(hostMessage)) {
				t.Errorf("message = %q, want %q", first(res.Stderr), first(string(hostMessage)))
			}
			for _, cmd := range [][]string{{"show", ":f"}, {"status", "--porcelain"}} {
				h := runHostApply(t, host, cmd...)
				o := runHostApply(t, ours, cmd...)
				if h != o {
					t.Errorf("%v = %q, want %q", cmd, o, h)
				}
			}
			h, _ := os.ReadFile(filepath.Join(host, "f"))
			o, _ := os.ReadFile(filepath.Join(ours, "f"))
			if string(h) != string(o) {
				t.Errorf("file = %q, want %q", o, h)
			}
		})
	}
}

func TestApplyIndexStdinAndEmptyParity(t *testing.T) {
	for _, tc := range []struct{ name, patch string }{
		{"patch", "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-old\n+new\n"},
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := t.TempDir()
			runHostApply(t, host, "init", "-q")
			if err := os.WriteFile(filepath.Join(host, "f"), []byte("old\n"), 0644); err != nil {
				t.Fatal(err)
			}
			runHostApply(t, host, "add", "f")
			ours := t.TempDir()
			if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
				t.Fatal(err)
			}
			c := exec.Command("git", "apply", "--index", "-")
			c.Dir = host
			c.Stdin = strings.NewReader(tc.patch)
			message, hostErr := c.CombinedOutput()
			rc := 0
			if hostErr != nil {
				rc = parityGitExitCode(t, hostErr)
			}
			ctx := WithCommandInput(context.Background(), strings.NewReader(tc.patch))
			res, err := Exec(ctx, ours, []string{"apply", "--index", "-"})
			if err != nil || res.ExitCode != rc || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(message), "\n", 2)[0] {
				t.Fatalf("native %+v (%v), host rc %d %q", res, err, rc, message)
			}
			for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
				h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
				if h != o {
					t.Errorf("%v: native %q, host %q", cmd, o, h)
				}
			}
		})
	}
}

func runHostApply(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command(realGitBin(t), args...)
	c.Dir = dir
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, b)
	}
	return string(b)
}

func TestApplyGeneratedPatchParity(t *testing.T) {
	binaryBase := make([]byte, 20000)
	x := uint32(1234567)
	for i := range binaryBase {
		x = x*1664525 + 1013904223
		binaryBase[i] = byte(x >> 24)
	}
	binaryChanged := append([]byte(nil), binaryBase...)
	copy(binaryChanged[10000:10012], []byte("delta patch!"))
	for _, tc := range []struct {
		name              string
		baseline, changed []byte
		reverse           bool
	}{
		{"text-no-newline", []byte("old"), []byte("new"), false},
		{"mode", []byte("old\n"), []byte("old\n"), false},
		{"binary-literal", nil, []byte{0, 1, 2, 3, 0, 255, 4}, false},
		{"binary-delta", binaryBase, binaryChanged, false},
		{"binary-delta-reverse", binaryBase, binaryChanged, true},
		{"reverse", []byte("old\n"), []byte("new\n"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := t.TempDir()
			runHostApply(t, host, "init", "-q")
			if tc.baseline != nil {
				if err := os.WriteFile(filepath.Join(host, "f"), tc.baseline, 0644); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, host, "add", "f")
			}
			runHostApply(t, host, "-c", "user.name=Test", "-c", "user.email=t@t", "commit", "--allow-empty", "-qm", "base")
			if err := os.WriteFile(filepath.Join(host, "f"), tc.changed, 0644); err != nil {
				t.Fatal(err)
			}
			if tc.name == "mode" {
				if err := os.Chmod(filepath.Join(host, "f"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			runHostApply(t, host, "add", "f")
			patch := runHostApply(t, host, "diff", "--cached", "--binary")
			if patch == "" {
				t.Fatal("empty generated patch")
			}
			if strings.HasPrefix(tc.name, "binary-delta") && !strings.Contains(patch, "delta ") {
				t.Fatal("host did not generate a delta patch")
			}
			if !tc.reverse {
				runHostApply(t, host, "reset", "--hard", "-q", "HEAD")
			}
			if err := os.WriteFile(filepath.Join(host, "p"), []byte(patch), 0644); err != nil {
				t.Fatal(err)
			}
			ours := t.TempDir()
			if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
				t.Fatal(err)
			}
			args := []string{"apply", "--binary", "--index"}
			if tc.reverse {
				args = append(args, "-R")
			}
			args = append(args, "p")
			c := exec.Command("git", args...)
			c.Dir = host
			hostMessage, hostErr := c.CombinedOutput()
			hostRC := 0
			if hostErr != nil {
				hostRC = parityGitExitCode(t, hostErr)
			}
			res, err := Exec(t.Context(), ours, args)
			if err != nil {
				t.Fatalf("native error: %v", err)
			}
			if res.ExitCode != hostRC || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(hostMessage), "\n", 2)[0] {
				t.Errorf("native rc %d, stderr %q; host rc %d, stderr %q", res.ExitCode, res.Stderr, hostRC, hostMessage)
			}
			for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
				h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
				if h != o {
					t.Errorf("%v: native %q, host %q", cmd, o, h)
				}
			}
			h, he := os.ReadFile(filepath.Join(host, "f"))
			o, oe := os.ReadFile(filepath.Join(ours, "f"))
			if (he == nil) != (oe == nil) || string(h) != string(o) {
				t.Errorf("worktree differs: native length %d (%v), host length %d (%v)", len(o), oe, len(h), he)
			}
		})
	}
}

func TestApplyMultiFileAndLinkParity(t *testing.T) {
	for _, tc := range []string{"multi-file", "symlink", "rename"} {
		link := tc == "symlink"
		rename := tc == "rename"
		name := "multi-file"
		if link {
			name = "symlink"
		}
		if rename {
			name = "rename"
		}
		t.Run(name, func(t *testing.T) {
			host := t.TempDir()
			runHostApply(t, host, "init", "-q")
			if link {
				if err := os.Symlink("first", filepath.Join(host, "link")); err != nil {
					t.Skip(err)
				}
				runHostApply(t, host, "add", "link")
			} else if rename {
				if err := os.Mkdir(filepath.Join(host, "sub"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(host, "sub", "old"), []byte("same\n"), 0644); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, host, "add", "sub/old")
			} else {
				for _, f := range []string{"change", "remove"} {
					if err := os.WriteFile(filepath.Join(host, f), []byte("old\n"), 0644); err != nil {
						t.Fatal(err)
					}
				}
				runHostApply(t, host, "add", "change", "remove")
			}
			runHostApply(t, host, "-c", "user.name=Test", "-c", "user.email=t@t", "commit", "-qm", "base")
			if link {
				if err := os.Remove(filepath.Join(host, "link")); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("second", filepath.Join(host, "link")); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, host, "add", "link")
			} else if rename {
				runHostApply(t, host, "mv", "sub/old", "sub/new")
			} else {
				if err := os.WriteFile(filepath.Join(host, "change"), []byte("new\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(host, "create"), []byte("made\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(filepath.Join(host, "remove")); err != nil {
					t.Fatal(err)
				}
				runHostApply(t, host, "add", "-A")
			}
			patch := runHostApply(t, host, "diff", "--cached", "--binary")
			runHostApply(t, host, "reset", "--hard", "-q", "HEAD")
			if err := os.WriteFile(filepath.Join(host, "p"), []byte(patch), 0644); err != nil {
				t.Fatal(err)
			}
			ours := t.TempDir()
			if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
				t.Fatal(err)
			}
			args := []string{"apply", "--index", "p"}
			c := exec.Command("git", args...)
			c.Dir = host
			if b, err := c.CombinedOutput(); err != nil {
				t.Fatalf("host: %v: %s", err, b)
			}
			res, err := Exec(t.Context(), ours, args)
			if err != nil || res.ExitCode != 0 {
				t.Fatalf("native: %+v, %v", res, err)
			}
			for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
				h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
				if h != o {
					t.Errorf("%v: native %q, host %q", cmd, o, h)
				}
			}
			if link {
				h, _ := os.Readlink(filepath.Join(host, "link"))
				o, _ := os.Readlink(filepath.Join(ours, "link"))
				if h != o {
					t.Errorf("link = %q, want %q", o, h)
				}
			} else if rename {
				for _, f := range []string{"sub/old", "sub/new"} {
					h, he := os.ReadFile(filepath.Join(host, f))
					o, oe := os.ReadFile(filepath.Join(ours, f))
					if (he == nil) != (oe == nil) || string(h) != string(o) {
						t.Errorf("%s: native length %d (%v), host length %d (%v)", f, len(o), oe, len(h), he)
					}
				}
			} else {
				for _, f := range []string{"change", "create", "remove"} {
					h, he := os.ReadFile(filepath.Join(host, f))
					o, oe := os.ReadFile(filepath.Join(ours, f))
					if (he == nil) != (oe == nil) || string(h) != string(o) {
						t.Errorf("%s: native %q (%v), host %q (%v)", f, o, oe, h, he)
					}
				}
			}
		})
	}
}

func TestApplyIndexFromSubfolder(t *testing.T) {
	host := t.TempDir()
	runHostApply(t, host, "init", "-q")
	if err := os.Mkdir(filepath.Join(host, "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "sub", "f"), []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runHostApply(t, host, "add", "sub/f")
	patch := "diff --git a/sub/f b/sub/f\n--- a/sub/f\n+++ b/sub/f\n@@ -1 +1 @@\n-old\n+new\n"
	if err := os.WriteFile(filepath.Join(host, "sub", "p"), []byte(patch), 0644); err != nil {
		t.Fatal(err)
	}
	ours := t.TempDir()
	if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("git", "apply", "--index", "p")
	c.Dir = filepath.Join(host, "sub")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("host: %v: %s", err, b)
	}
	res, err := Exec(t.Context(), filepath.Join(ours, "sub"), []string{"apply", "--index", "p"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("native %+v %v", res, err)
	}
	for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
		h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
		if h != o {
			t.Errorf("%v: native %q, host %q", cmd, o, h)
		}
	}
	for _, d := range []string{host, ours} {
		if b, _ := os.ReadFile(filepath.Join(d, "sub", "f")); string(b) != "new\n" {
			t.Errorf("%s/f = %q", d, b)
		}
	}
}

func TestApplyIndexSecondFailureIsAtomic(t *testing.T) {
	host := t.TempDir()
	runHostApply(t, host, "init", "-q")
	for _, f := range []string{"a", "b"} {
		if err := os.WriteFile(filepath.Join(host, f), []byte("old\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	runHostApply(t, host, "add", "a", "b")
	patch := "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-old\n+new\n" +
		"diff --git a/b b/b\n--- a/b\n+++ b/b\n@@ -1 +1 @@\n-wrong\n+new\n"
	if err := os.WriteFile(filepath.Join(host, "p"), []byte(patch), 0644); err != nil {
		t.Fatal(err)
	}
	ours := t.TempDir()
	if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"--index", "--check --index", "--cached"} {
		args := append([]string{"apply"}, strings.Fields(option)...)
		args = append(args, "p")
		c := exec.Command("git", args...)
		c.Dir = host
		hostMessage, hostErr := c.CombinedOutput()
		hostRC := 0
		if hostErr != nil {
			hostRC = parityGitExitCode(t, hostErr)
		}
		res, err := Exec(t.Context(), ours, args)
		if err != nil {
			t.Fatalf("native %s: %v", option, err)
		}
		if res.ExitCode != hostRC || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(hostMessage), "\n", 2)[0] {
			t.Errorf("%s: native rc %d %q; host rc %d %q", option, res.ExitCode, res.Stderr, hostRC, hostMessage)
		}
		for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
			h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
			if h != o {
				t.Errorf("%s %v: native %q, host %q", option, cmd, o, h)
			}
		}
		for _, f := range []string{"a", "b"} {
			h, _ := os.ReadFile(filepath.Join(host, f))
			o, _ := os.ReadFile(filepath.Join(ours, f))
			if string(h) != string(o) {
				t.Errorf("%s %s: native %q, host %q", option, f, o, h)
			}
		}
	}
}

func TestApplyIndexStripParity(t *testing.T) {
	for _, tc := range []struct{ flag, path, patchPath string }{
		{"-p0", "a/f", "a/f"},
		{"-p2", "f", "a/x/f"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			host := t.TempDir()
			runHostApply(t, host, "init", "-q")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(host, tc.path)), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(host, tc.path), []byte("old\n"), 0644); err != nil {
				t.Fatal(err)
			}
			runHostApply(t, host, "add", tc.path)
			patch := "diff --git " + tc.patchPath + " " + tc.patchPath + "\n--- " + tc.patchPath + "\n+++ " + tc.patchPath + "\n@@ -1 +1 @@\n-old\n+new\n"
			if err := os.WriteFile(filepath.Join(host, "p"), []byte(patch), 0644); err != nil {
				t.Fatal(err)
			}
			ours := t.TempDir()
			if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
				t.Fatal(err)
			}
			args := []string{"apply", "--index", tc.flag, "p"}
			c := exec.Command("git", args...)
			c.Dir = host
			hostMessage, hostErr := c.CombinedOutput()
			rc := 0
			if hostErr != nil {
				rc = parityGitExitCode(t, hostErr)
			}
			res, err := Exec(t.Context(), ours, args)
			if err != nil || res.ExitCode != rc || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(hostMessage), "\n", 2)[0] {
				t.Fatalf("native %+v (%v), host rc %d %q", res, err, rc, hostMessage)
			}
			for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
				h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
				if h != o {
					t.Errorf("%v native %q host %q", cmd, o, h)
				}
			}
		})
	}
}

func TestApplyBinaryMismatchParity(t *testing.T) {
	host := t.TempDir()
	runHostApply(t, host, "init", "-q")
	if err := os.WriteFile(filepath.Join(host, "f"), []byte("old\x00data"), 0644); err != nil {
		t.Fatal(err)
	}
	runHostApply(t, host, "add", "f")
	if err := os.WriteFile(filepath.Join(host, "f"), []byte("new\x00data"), 0644); err != nil {
		t.Fatal(err)
	}
	patch := runHostApply(t, host, "diff", "--binary")
	if err := os.WriteFile(filepath.Join(host, "f"), []byte("other\x00data"), 0644); err != nil {
		t.Fatal(err)
	}
	runHostApply(t, host, "add", "f")
	if err := os.WriteFile(filepath.Join(host, "p"), []byte(patch), 0644); err != nil {
		t.Fatal(err)
	}
	ours := t.TempDir()
	if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
		t.Fatal(err)
	}
	args := []string{"apply", "--cached", "p"}
	c := exec.Command("git", args...)
	c.Dir = host
	message, hostErr := c.CombinedOutput()
	rc := 0
	if hostErr != nil {
		rc = parityGitExitCode(t, hostErr)
	}
	res, err := Exec(t.Context(), ours, args)
	if err != nil || res.ExitCode != rc || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(message), "\n", 2)[0] {
		t.Fatalf("native %+v (%v), host rc %d %q", res, err, rc, message)
	}
	for _, cmd := range [][]string{{"status", "--porcelain"}, {"ls-files", "-s"}} {
		h, o := runHostApply(t, host, cmd...), runHostApply(t, ours, cmd...)
		if h != o {
			t.Errorf("%v native %q host %q", cmd, o, h)
		}
	}
}

func TestApplyCheckStdinUntrackedParity(t *testing.T) {
	host := t.TempDir()
	runHostApply(t, host, "init", "-q")
	if err := os.WriteFile(filepath.Join(host, "f"), []byte("old\n"), 0644); err != nil {
		t.Fatal(err)
	}
	ours := t.TempDir()
	if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
		t.Fatal(err)
	}
	patch := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -1 +1 @@\n-old\n+new\n"
	c := exec.Command("git", "apply", "--check", "-")
	c.Dir = host
	c.Stdin = strings.NewReader(patch)
	message, hostErr := c.CombinedOutput()
	rc := 0
	if hostErr != nil {
		rc = parityGitExitCode(t, hostErr)
	}
	res, err := Exec(WithCommandInput(t.Context(), strings.NewReader(patch)), ours, []string{"apply", "--check"})
	if err != nil || res.ExitCode != rc || strings.SplitN(res.Stderr, "\n", 2)[0] != strings.SplitN(string(message), "\n", 2)[0] {
		t.Fatalf("native %+v (%v), host rc %d %q", res, err, rc, message)
	}
	for _, d := range []string{host, ours} {
		if b, _ := os.ReadFile(filepath.Join(d, "f")); string(b) != "old\n" {
			t.Errorf("%s changed to %q", d, b)
		}
	}
}

// parityGitExitCode distinguishes a Git failure from a failure to launch Git.
func parityGitExitCode(t *testing.T, err error) int {
	t.Helper()
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("launch host git: %v", err)
	}
	return exit.ExitCode()
}
