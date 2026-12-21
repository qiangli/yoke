package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pathspecRepo builds the same repository every time: four tracked files,
// then a change staged in other.txt, changes not staged in a.txt, b.txt
// and dir/c.txt, gone.txt deleted from disk, and one untracked file.
func pathspecRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	hostGit(t, dir, "init", "-q", "-b", "main")
	for _, name := range []string{"a.txt", "b.txt", "dir/c.txt", "other.txt", "gone.txt"} {
		write(name, "one\n")
	}
	hostGit(t, dir, "add", ".")
	hostGit(t, dir, "commit", "-qm", "base")
	write("other.txt", "staged\n")
	hostGit(t, dir, "add", "other.txt")
	write("a.txt", "two\n")
	write("b.txt", "two\n")
	write("dir/c.txt", "two\n")
	write("untracked.txt", "new\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// repoState is what a commit leaves behind, as host git reports it.
func repoState(t *testing.T, dir string) string {
	t.Helper()
	return "tree:\n" + hostGit(t, dir, "ls-tree", "-r", "HEAD") +
		"status:\n" + hostGit(t, dir, "status", "--porcelain") +
		"count: " + hostGit(t, dir, "rev-list", "--count", "HEAD")
}

func engineCommit(t *testing.T, cwd string, args ...string) (*ExecResult, error) {
	t.Helper()
	full := append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "commit"}, args...)
	return Exec(context.Background(), cwd, full)
}

// Each form is run by host git in one copy of the repository and by the
// engine in another; both must leave the same tree and the same status.
func TestNativeCommitPathspecMatchesHostGit(t *testing.T) {
	tests := []struct {
		name string
		sub  string // directory the command runs in, relative to the root
		args []string
	}{
		{"several paths after --", "", []string{"-q", "-m", "msg", "--", "a.txt", "b.txt", "dir/c.txt", "gone.txt"}},
		{"paths with no --", "", []string{"-q", "-m", "msg", "a.txt", "b.txt"}},
		{"one path leaves the staged one alone", "", []string{"-qm", "msg", "--", "a.txt"}},
		{"a directory", "", []string{"-q", "-m", "msg", "--", "dir"}},
		{"relative to a subdirectory", "dir", []string{"-q", "-m", "msg", "--", "c.txt", "../a.txt"}},
		{"a deleted file", "", []string{"-q", "-m", "msg", "--", "gone.txt"}},
		{"the staged path itself", "", []string{"-q", "-m", "msg", "--", "other.txt"}},
		{"--only", "", []string{"-q", "--only", "-m", "msg", "--", "a.txt"}},
		{"amend with a path", "", []string{"-q", "--amend", "-m", "msg", "--", "a.txt"}},
		{"a glob", "", []string{"-q", "-m", "msg", "--", "*.txt"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, engine := pathspecRepo(t), pathspecRepo(t)
			hostGit(t, filepath.Join(host, tt.sub), append([]string{"commit"}, tt.args...)...)
			res, err := engineCommit(t, filepath.Join(engine, tt.sub), tt.args...)
			if err != nil || res == nil || res.ExitCode != 0 {
				t.Fatalf("engine commit = %+v, %v", res, err)
			}
			if want, got := repoState(t, host), repoState(t, engine); got != want {
				t.Errorf("state after commit differs\nhost git:\n%s\nengine:\n%s", want, got)
			}
		})
	}
}

func TestNativeCommitPathspecRacyIndex(t *testing.T) {
	needHostGit(t)
	build := func() string {
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		// Model a filesystem where the same-size edit cannot be distinguished
		// by ctime or subsecond stat fields, without relying on clock speed.
		hostGit(t, dir, "config", "core.trustctime", "false")
		hostGit(t, dir, "config", "core.checkStat", "minimal")
		stamp := time.Unix(1600000000, 0)
		setTime := func(name string) {
			t.Helper()
			if err := os.Chtimes(filepath.Join(dir, name), stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		write(t, dir, "a.txt", "one\n")
		write(t, dir, "b.txt", "one\n")
		setTime("b.txt")
		hostGit(t, dir, "add", ".")
		hostGit(t, dir, "commit", "-qm", "base")
		write(t, dir, "a.txt", "two\n")
		write(t, dir, "b.txt", "two\n")
		setTime("b.txt")
		setTime(".git/index")
		return dir
	}
	host, engine := build(), build()
	hostGit(t, host, "commit", "-qm", "msg", "--", "a.txt")
	res, err := engineCommit(t, engine, "-qm", "msg", "--", "a.txt")
	if err != nil || res == nil || res.ExitCode != 0 {
		t.Fatalf("engine commit = %+v, %v", res, err)
	}
	want := hostGit(t, host, "status", "--porcelain")
	if want != " M b.txt\n" {
		t.Fatalf("host did not see the uncommitted edit: %q", want)
	}
	if got := hostGit(t, engine, "status", "--porcelain"); got != want {
		t.Fatalf("status after native commit = %q, want %q", got, want)
	}
}

func TestNativeCommitPathspecFromStdin(t *testing.T) {
	dir := pathspecRepo(t)
	msg := filepath.Join(t.TempDir(), "msg")
	if err := os.WriteFile(msg, []byte("from stdin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(msg)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = in
	t.Cleanup(func() { os.Stdin = old; in.Close() })

	res, err := engineCommit(t, dir, "-F", "-", "--", "a.txt", "b.txt", "dir/c.txt", "gone.txt")
	if err != nil || res == nil || res.ExitCode != 0 {
		t.Fatalf("commit -F - -- A B C D = %+v, %v", res, err)
	}
	if got := hostGit(t, dir, "show", "--format=%s", "--name-only", "HEAD"); got != "from stdin\n\na.txt\nb.txt\ndir/c.txt\ngone.txt\n" {
		t.Errorf("commit holds %q", got)
	}
	if got := hostGit(t, dir, "diff", "--cached", "--name-only"); got != "other.txt\n" {
		t.Errorf("still staged = %q, want other.txt", got)
	}
}

func TestNativeCommitPathspecRefusals(t *testing.T) {
	tests := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"unknown path", []string{"-m", "msg", "--", "a.txt", "nope.txt"}, 1, "pathspec 'nope.txt' did not match any file(s) known to git"},
		{"untracked path", []string{"-m", "msg", "--", "untracked.txt"}, 1, "pathspec 'untracked.txt' did not match any file(s) known to git"},
		{"with -a", []string{"-a", "-m", "msg", "--", "a.txt"}, 128, "with -a does not make sense"},
		{"outside the repository", []string{"-m", "msg", "--", "../x"}, 128, "is outside repository"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := pathspecRepo(t)
			before := repoState(t, dir)
			_, hostErr, hostCode := hostGitCode(t, dir, append([]string{"commit"}, tt.args...)...)
			if hostCode != tt.code || !strings.Contains(hostErr, tt.want) {
				t.Fatalf("host git: exit %d, stderr %q; the test's expectation is wrong", hostCode, hostErr)
			}
			res, err := engineCommit(t, dir, tt.args...)
			if err != nil || res == nil {
				t.Fatalf("engine commit = %+v, %v", res, err)
			}
			if res.ExitCode != tt.code || !strings.Contains(res.Stderr, tt.want) {
				t.Errorf("exit %d, stderr %q; want exit %d and %q", res.ExitCode, res.Stderr, tt.code, tt.want)
			}
			if after := repoState(t, dir); after != before {
				t.Errorf("a refused commit changed the repository\nbefore:\n%s\nafter:\n%s", before, after)
			}
		})
	}
}

// A submodule pointer is committed by path, the way a pin bump is.
func TestNativeCommitPathspecGitlink(t *testing.T) {
	build := func() string {
		dir := t.TempDir()
		sub := filepath.Join(dir, "sub")
		if err := os.Mkdir(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		hostGit(t, dir, "init", "-q", "-b", "main")
		hostGit(t, sub, "init", "-q", "-b", "main")
		hostGit(t, sub, "commit", "-q", "--allow-empty", "-m", "one")
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("one\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		hostGit(t, dir, "add", "sub", "f.txt")
		hostGit(t, dir, "commit", "-qm", "base")
		hostGit(t, sub, "commit", "-q", "--allow-empty", "-m", "two")
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("two\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		hostGit(t, dir, "add", "f.txt")
		return dir
	}
	host, engine := build(), build()
	hostGit(t, host, "commit", "-qm", "bump", "--", "sub")
	res, err := engineCommit(t, engine, "-qm", "bump", "--", "sub")
	if err != nil || res == nil || res.ExitCode != 0 {
		t.Fatalf("engine commit = %+v, %v", res, err)
	}
	mode := func(dir string) string {
		fields := strings.Fields(hostGit(t, dir, "ls-tree", "HEAD", "sub"))
		if len(fields) < 3 {
			t.Fatalf("no sub entry in %s", dir)
		}
		return fields[0] + " " + fields[1]
	}
	if mode(engine) != "160000 commit" {
		t.Errorf("sub is recorded as %q, want a gitlink", mode(engine))
	}
	want := strings.TrimSpace(hostGit(t, filepath.Join(engine, "sub"), "rev-parse", "HEAD"))
	if got := strings.Fields(hostGit(t, engine, "ls-tree", "HEAD", "sub"))[2]; got != want {
		t.Errorf("sub pinned at %s, want its checkout's HEAD %s", got, want)
	}
	if h, e := hostGit(t, host, "status", "--porcelain"), hostGit(t, engine, "status", "--porcelain"); h != e {
		t.Errorf("status differs: host git %q, engine %q", h, e)
	}
}
