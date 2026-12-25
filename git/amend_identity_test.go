package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// identityEnv clears what the machine sets and gives the test a home of its
// own, so both gits see the same configuration.
func identityEnv(t *testing.T, env map[string]string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		for _, field := range []string{"NAME", "EMAIL", "DATE"} {
			key := "GIT_" + role + "_" + field
			t.Setenv(key, "")
			os.Unsetenv(key)
		}
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// plainGit runs host git in the environment of the test, unlike hostGit,
// which sets an identity.
func plainGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

const whoFormat = "--format=%an <%ae> %ad | %cn <%ce> %cd"

func who(t *testing.T, dir string) string {
	t.Helper()
	return strings.TrimSpace(hostGit(t, dir, "log", "-1", "--date=raw", whoFormat))
}

func engine(t *testing.T, dir string, args ...string) {
	t.Helper()
	res, err := Exec(context.Background(), dir, args)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v: %v %+v", args, err, res)
	}
}

// TestCommitIdentityMatchesHostGit compares author, committer and both dates
// with host git, for the argv engine and the typed call.
func TestCommitIdentityMatchesHostGit(t *testing.T) {
	needHostGit(t)
	both := map[string]string{
		"GIT_AUTHOR_NAME": "Env", "GIT_AUTHOR_EMAIL": "env@x", "GIT_AUTHOR_DATE": "1700000000 +0200",
		"GIT_COMMITTER_NAME": "Com", "GIT_COMMITTER_EMAIL": "com@x", "GIT_COMMITTER_DATE": "2024-02-03T04:05:06-05:00",
	}
	dates := map[string]string{"GIT_AUTHOR_DATE": "Thu, 07 Apr 2005 22:13:13 +0200", "GIT_COMMITTER_DATE": "@1700000001 -0330"}
	with := func(base map[string]string, more ...string) map[string]string {
		out := map[string]string{}
		for k, v := range base {
			out[k] = v
		}
		for i := 0; i < len(more); i += 2 {
			out[more[i]] = more[i+1]
		}
		return out
	}
	cases := []struct {
		name   string
		env    map[string]string
		config []string
	}{
		{"env for both", both, nil},
		{"committer env only", with(dates, "GIT_COMMITTER_NAME", "Com", "GIT_COMMITTER_EMAIL", "com@x"), nil},
		{"author env only", with(dates, "GIT_AUTHOR_NAME", "Env", "GIT_AUTHOR_EMAIL", "env@x"), nil},
		{"one field", with(dates, "GIT_COMMITTER_NAME", "Com"), nil},
		{"configured roles", dates, []string{"author.name", "CA", "committer.email", "cc@x"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			identityEnv(t, c.env)
			want := ""
			for _, by := range []string{"host", "engine", "typed"} {
				dir := t.TempDir()
				hostGit(t, dir, "init", "-q")
				for i, kv := 0, append([]string{"user.name", "Conf", "user.email", "conf@x"}, c.config...); i < len(kv); i += 2 {
					hostGit(t, dir, "config", kv[i], kv[i+1])
				}
				write(t, dir, "f", "1\n")
				hostGit(t, dir, "add", ".")
				switch by {
				case "host":
					if out, err := plainGit(t, dir, "commit", "-qm", "m"); err != nil {
						t.Fatal(out)
					}
					want = who(t, dir)
					continue
				case "engine":
					engine(t, dir, "commit", "-m", "m")
				case "typed":
					if _, err := Commit(CommitOptions{RepoPath: dir, Message: "m"}); err != nil {
						t.Fatal(err)
					}
				}
				if got := who(t, dir); got != want {
					t.Errorf("%s:\n got %s\nwant %s", by, got, want)
				}
			}
		})
	}
}

// A date that cannot be read stops the commit; it is never replaced by now.
func TestCommitRefusesUnreadableDate(t *testing.T) {
	needHostGit(t)
	identityEnv(t, nil)
	dir := keepRepo(t)
	before := hostGit(t, dir, "rev-parse", "HEAD")
	t.Setenv("GIT_COMMITTER_DATE", "not a date")
	res, err := Exec(context.Background(), dir, []string{"commit", "--allow-empty", "-m", "m"})
	if err != nil || res.ExitCode != 128 || !strings.Contains(res.Stderr, "GIT_COMMITTER_DATE") {
		t.Errorf("engine: %v %+v", err, res)
	}
	if _, err := Commit(CommitOptions{RepoPath: dir, Message: "m", AllowEmpty: true}); err == nil {
		t.Error("typed: committed")
	}
	os.Unsetenv("GIT_COMMITTER_DATE")
	if after := hostGit(t, dir, "rev-parse", "HEAD"); after != before {
		t.Error("HEAD moved")
	}
}

// The other commands that write a commit or a tag name the committer too.
func TestCommitterOfOtherCommands(t *testing.T) {
	needHostGit(t)
	identityEnv(t, map[string]string{
		"GIT_COMMITTER_NAME": "Com", "GIT_COMMITTER_EMAIL": "com@x", "GIT_COMMITTER_DATE": "1700000001 +0000",
		"GIT_AUTHOR_DATE": "1700000000 +0000",
	})
	for _, c := range []struct {
		name string
		args []string
		read []string
	}{
		{"cherry-pick", []string{"cherry-pick", "other"}, []string{"log", "-1", "--date=raw", whoFormat}},
		{"revert", []string{"revert", "--no-edit", "HEAD"}, []string{"log", "-1", "--date=raw", whoFormat}},
		{"merge", []string{"merge", "--no-ff", "-m", "m", "ahead"}, []string{"log", "-1", "--date=raw", whoFormat + " %P"}},
		{"three-way merge", []string{"merge", "-m", "m", "other"}, []string{"log", "-1", "--date=raw", whoFormat + " %P"}},
		{"tag", []string{"tag", "-a", "-m", "m", "v1"}, []string{"for-each-ref", "--format=%(taggername) %(taggeremail) %(taggerdate:raw)", "refs/tags/v1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			host := t.TempDir()
			hostGit(t, host, "init", "-q", "-b", "main")
			hostGit(t, host, "config", "user.name", "Conf")
			hostGit(t, host, "config", "user.email", "conf@x")
			write(t, host, "f", "1\n")
			hostGit(t, host, "add", ".")
			hostGit(t, host, "commit", "-qm", "one", "--date=1600000000 +0000")
			hostGit(t, host, "branch", "other")
			write(t, host, "f", "2\n")
			hostGit(t, host, "commit", "-qam", "two")
			hostGit(t, host, "checkout", "-qb", "ahead")
			write(t, host, "h", "1\n")
			hostGit(t, host, "add", ".")
			hostGit(t, host, "commit", "-qm", "ahead")
			hostGit(t, host, "checkout", "-q", "other")
			write(t, host, "g", "1\n")
			hostGit(t, host, "add", ".")
			hostGit(t, host, "commit", "-qm", "other", "--date=1600000001 +0000")
			hostGit(t, host, "checkout", "-q", "main")
			ours := t.TempDir()
			if err := os.CopyFS(ours, os.DirFS(host)); err != nil {
				t.Fatal(err)
			}
			if out, err := plainGit(t, host, c.args...); err != nil {
				t.Fatal(out)
			}
			if c.args[0] == "merge" {
				if _, err := Merge(MergeOptions{RepoPath: ours, Ref: c.args[len(c.args)-1], NoFF: true, Message: "m"}); err != nil {
					t.Fatal(err)
				}
			} else {
				engine(t, ours, c.args...)
			}
			if got, want := hostGit(t, ours, c.read...), hostGit(t, host, c.read...); got != want {
				t.Errorf("got  %swant %s", got, want)
			}
		})
	}
}

// TestAmendKeepsParentsAndAuthor: an amended merge stays a merge, and the
// author of the commit stays whoever amends it.
func TestAmendKeepsParentsAndAuthor(t *testing.T) {
	needHostGit(t)
	identityEnv(t, map[string]string{
		"GIT_AUTHOR_NAME": "Env", "GIT_AUTHOR_EMAIL": "env@x",
		"GIT_COMMITTER_NAME": "Com", "GIT_COMMITTER_EMAIL": "com@x", "GIT_COMMITTER_DATE": "1700000001 +0000",
	})
	build := func(t *testing.T, merge bool) string {
		dir := t.TempDir()
		hostGit(t, dir, "init", "-q", "-b", "main")
		write(t, dir, "f", "1\n")
		hostGit(t, dir, "add", ".")
		hostGit(t, dir, "commit", "-qm", "one", "--date=1600000000 +0000")
		if merge {
			hostGit(t, dir, "checkout", "-qb", "a")
			hostGit(t, dir, "commit", "-qm", "a", "--allow-empty", "--date=1600000000 +0000")
			hostGit(t, dir, "checkout", "-qb", "b", "main")
			hostGit(t, dir, "commit", "-qm", "b", "--allow-empty", "--date=1600000000 +0000")
			hostGit(t, dir, "checkout", "-q", "main")
			hostGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge", "a", "b")
		}
		return dir
	}
	for _, merge := range []bool{true, false} {
		for _, how := range []string{"engine", "engine with a path", "typed", "typed --author"} {
			name := how + " single"
			if merge {
				name = how + " merge"
			}
			t.Run(name, func(t *testing.T) {
				dir := build(t, merge)
				parents := hostGit(t, dir, "log", "-1", "--format=%P")
				if n := len(strings.Fields(parents)); merge && n < 3 {
					t.Fatalf("the merge has %d parents", n)
				}
				author := hostGit(t, dir, "log", "-1", "--date=raw", "--format=%an <%ae> %ad")
				write(t, dir, "f", "2\n")
				switch how {
				case "engine":
					hostGit(t, dir, "add", ".")
					engine(t, dir, "commit", "--amend", "-m", "new")
				case "engine with a path":
					engine(t, dir, "commit", "--amend", "-m", "new", "--", "f")
				case "typed", "typed --author":
					hostGit(t, dir, "add", ".")
					opts := CommitOptions{RepoPath: dir, Message: "new", Amend: true}
					if how != "typed" {
						opts.AuthorName, opts.AuthorEmail = "Flag", "flag@x"
						_, date, _ := strings.Cut(author, "> ")
						author = "Flag <flag@x> " + date
					}
					if _, err := Commit(opts); err != nil {
						t.Fatal(err)
					}
				}
				if got := hostGit(t, dir, "log", "-1", "--format=%P"); got != parents {
					t.Errorf("parents %q, want %q", got, parents)
				}
				if got := hostGit(t, dir, "log", "-1", "--date=raw", "--format=%an <%ae> %ad"); got != author {
					t.Errorf("author %q, want %q", got, author)
				}
				if got := hostGit(t, dir, "log", "-1", "--date=raw", "--format=%s %cn %cd"); got != "new Com 1700000001 +0000\n" {
					t.Errorf("got %q", got)
				}
				if got := hostGit(t, dir, "show", "HEAD:f"); got != "2\n" {
					t.Errorf("f is %q", got)
				}
			})
		}
	}
}
