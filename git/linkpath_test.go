package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinkedRepositorySelectors(t *testing.T) {
	for _, argv := range [][]string{
		{"-C", "lsub/../r", "commit", "--allow-empty", "-m", "linked"},
		{"-C", "lsub", "-C", "../r", "commit", "--allow-empty", "-m", "linked"},
		{"-C", "lsub", "--git-dir=../r/.git", "update-ref", "refs/heads/door", "main"},
	} {
		t.Run(strings.Join(argv, "_"), func(t *testing.T) {
			world := func() string {
				top := t.TempDir()
				for _, p := range []string{"r", "top/deep/r", "top/deep/sub"} {
					if err := os.MkdirAll(filepath.Join(top, p), 0755); err != nil {
						t.Fatal(err)
					}
				}
				for _, p := range []string{"r", "top/deep/r"} {
					d := filepath.Join(top, p)
					for _, args := range [][]string{{"init", "-q", "-b", "main"}} {
						cmd := exec.Command("/usr/bin/git", args...)
						cmd.Dir = d
						if out, err := cmd.CombinedOutput(); err != nil {
							t.Fatalf("seed git: %v: %s", err, out)
						}
					}
					if err := os.WriteFile(filepath.Join(d, "marker"), []byte(p+"\n"), 0644); err != nil {
						t.Fatal(err)
					}
					for _, args := range [][]string{{"add", "marker"}, {"-c", "user.name=Test", "-c", "user.email=test@example.test", "commit", "-q", "-m", "base"}} {
						cmd := exec.Command("/usr/bin/git", args...)
						cmd.Dir = d
						if out, err := cmd.CombinedOutput(); err != nil {
							t.Fatalf("seed git: %v: %s", err, out)
						}
					}
				}
				if err := os.Symlink("top/deep/sub", filepath.Join(top, "lsub")); err != nil {
					t.Skipf("symlink: %v", err)
				}
				return top
			}
			for _, pair := range [][2]string{{"GIT_AUTHOR_NAME", "Test"}, {"GIT_AUTHOR_EMAIL", "test@example.test"}, {"GIT_COMMITTER_NAME", "Test"}, {"GIT_COMMITTER_EMAIL", "test@example.test"}, {"GIT_AUTHOR_DATE", "2001-01-01T00:00:00Z"}, {"GIT_COMMITTER_DATE", "2001-01-01T00:00:00Z"}} {
				t.Setenv(pair[0], pair[1])
			}
			host, native := world(), world()
			hcmd := exec.Command("/usr/bin/git", argv...)
			hcmd.Dir = host
			hout, herr := hcmd.CombinedOutput()
			res, nerr := Exec(context.Background(), native, argv)
			if nerr != nil {
				t.Fatal(nerr)
			}
			if (herr == nil) != (res.ExitCode == 0) {
				t.Fatalf("host %v %s; native %d %s", herr, hout, res.ExitCode, res.Stderr)
			}
			if string(hout) != res.Stdout+res.Stderr {
				t.Errorf("stdout/stderr differ: host %q native %q", hout, res.Stdout+res.Stderr)
			}
			for _, repo := range []string{"r", "top/deep/r"} {
				for _, top := range []string{host, native} {
					if b, err := os.ReadFile(filepath.Join(top, repo, "marker")); err != nil || string(b) != repo+"\n" {
						t.Errorf("%s marker: %q %v", repo, b, err)
					}
				}
				index := func(top string) string {
					cmd := exec.Command("/usr/bin/git", "ls-files", "--stage")
					cmd.Dir = filepath.Join(top, repo)
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("index: %v: %s", err, out)
					}
					return string(out)
				}
				if index(host) != index(native) {
					t.Errorf("%s index differs", repo)
				}
				for _, ref := range []string{"refs/heads/main", "refs/heads/door"} {
					read := func(top string) string {
						b, _ := os.ReadFile(filepath.Join(top, repo, ".git", filepath.FromSlash(ref)))
						return string(b)
					}
					if read(host) != read(native) {
						t.Errorf("%s %s differs", repo, ref)
					}
				}
			}
		})
	}
}

func TestResolveLinkedParents(t *testing.T) {
	top := t.TempDir()
	if err := os.MkdirAll(filepath.Join(top, "deep", "sub"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deep/sub", filepath.Join(top, "link")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink("link", filepath.Join(top, "link2")); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(top, "deep"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link/..", "link2/.."} {
		got, err := ResolvePath(top, name, false)
		if err != nil || got != want {
			t.Errorf("%s: %s %v", name, got, err)
		}
	}
	if err := os.Symlink("missing", filepath.Join(top, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePath(top, "dangling/..", false); err == nil {
		t.Error("dangling link accepted")
	}
	if err := os.WriteFile(filepath.Join(top, "file"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("file", filepath.Join(top, "filelink")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePath(top, "filelink/..", false); err == nil {
		t.Error("file link accepted")
	}
	if _, err := os.Lstat("/tmp"); err == nil {
		a, ea := ResolvePath("/tmp", ".", false)
		b, eb := ResolvePath("/private/tmp", ".", false)
		if ea == nil && eb == nil && a != b {
			t.Errorf("tmp aliases: %q != %q", a, b)
		}
	}
}

func TestInitLinkedParentAndEmptyDashC(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(top, "deep", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("deep/sub", filepath.Join(top, "link")); err != nil {
		t.Skip(err)
	}

	// Typed Init with linked parent must initialize physical deep/typed/.git, never lexical top/typed/.git.
	initRes, err := Init(InitOptions{Path: top + "/link/../typed"})
	if err != nil {
		t.Fatalf("Init linked parent: %v", err)
	}
	wantMsg := "Initialized empty Git repository in " + filepath.ToSlash(filepath.Join(top, "deep", "typed")) + "/.git/"
	if initRes.Message != wantMsg {
		t.Fatalf("Init message = %q, want %q", initRes.Message, wantMsg)
	}
	if _, err := os.Stat(filepath.Join(top, "deep", "typed", ".git", "HEAD")); err != nil {
		t.Fatalf("missing physical .git/HEAD: %v", err)
	}
	for _, sub := range []string{"hooks", "info"} {
		if fi, err := os.Stat(filepath.Join(top, "deep", "typed", ".git", sub)); err != nil || !fi.IsDir() {
			t.Fatalf("missing template %s dir: %v", sub, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(top, "typed")); !os.IsNotExist(err) {
		t.Fatalf("lexical path unexpectedly created: %v", err)
	}

	// Exec init and bare init through linked parent must match /usr/bin/git.
	res, err := Exec(context.Background(), top, []string{"init", "link/../exec-repo"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec init linked parent: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(top, "deep", "exec-repo", ".git", "HEAD")); err != nil {
		t.Fatalf("missing physical exec-repo .git/HEAD: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(top, "exec-repo")); !os.IsNotExist(err) {
		t.Fatalf("lexical exec-repo unexpectedly created: %v", err)
	}

	res, err = Exec(context.Background(), top, []string{"init", "--bare", "link/../bare.git"})
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("Exec init --bare linked parent: res=%+v err=%v", res, err)
	}
	if fi, err := os.Stat(filepath.Join(top, "deep", "bare.git", "hooks")); err != nil || !fi.IsDir() {
		t.Fatalf("missing bare hooks dir: %v", err)
	}

	// Empty -C "" is a no-op in Git.
	res, err = Exec(context.Background(), filepath.Join(top, "deep", "typed"), []string{"-C", "", "rev-parse", "--git-dir"})
	if err != nil || res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != ".git" {
		t.Fatalf("Exec -C empty: res=%+v err=%v", res, err)
	}
}
