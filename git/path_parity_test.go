package git

import (
	"path/filepath"
	"testing"
)

func TestNativeGitParityReads(t *testing.T) {
	needHostGit(t)
	isolateGlobalConfig(t)
	t.Setenv("LC_ALL", "C")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	repo := pathspecRepo(t)
	check := func(t *testing.T, dir string, args ...string) {
		t.Helper()
		want, err := runHost(t.Context(), dir, args)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Exec(t.Context(), dir, args)
		if err != nil || got == nil || *got != *want {
			t.Fatalf("%q: native %+v, %v; host %+v", args, got, err, want)
		}
	}

	t.Run("paths", func(t *testing.T) {
		write(t, repo, "dir/new", "untracked\n")
		write(t, repo, "dir/added", "staged\n")
		hostGit(t, repo, "add", "dir/added")
		write(t, repo, "dir/added", "edited again\n")
		write(t, repo, "extra/sub/untracked", "untracked\n")
		for _, paths := range [][]string{{"dir"}, {"dir/c.txt"}, {"gone.txt"}, {"other.txt"}, {"missing"}, {"extra/sub/untracked"}, {"--", "a.txt", "untracked.txt"}, {"dir/*.txt"}} {
			check(t, repo, append([]string{"status", "--short"}, paths...)...)
			check(t, repo, append([]string{"status"}, paths...)...)
		}
		check(t, filepath.Join(repo, "dir"), "status", "--short", ".", "../gone.txt")
		check(t, filepath.Join(repo, "dir"), "status", ".")
		check(t, repo, "diff")
	})

	t.Run("contains and merge format", func(t *testing.T) {
		dir := pathspecRepo(t)
		hostGit(t, dir, "branch", "old")
		hostGit(t, dir, "commit", "-qm", "side")
		hostGit(t, dir, "branch", "side")
		hostGit(t, dir, "checkout", "-q", "old")
		hostGit(t, dir, "merge", "--no-ff", "-qm", "merge", "side")
		hostGit(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD")
		hostGit(t, dir, "update-ref", "refs/remotes/origin/old", "HEAD^")
		hostGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
		for _, rev := range []string{"HEAD", "side", "HEAD^"} {
			check(t, dir, "branch", "--contains", rev)
			check(t, dir, "branch", "-r", "--contains", rev)
			check(t, dir, "branch", "-a", "--contains", rev)
		}
		hostGit(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/old")
		check(t, dir, "branch", "-r", "--contains", "HEAD")
		check(t, dir, "show", "-s", "--format=%cI", "HEAD")
		check(t, dir, "show", "-s", "--format=%H %P %s", "HEAD")
	})

	t.Run("scoped config", func(t *testing.T) {
		dir := t.TempDir()
		for _, scope := range []string{"global", "system"} {
			write(t, dir, scope, "[demo]\nvalue = "+scope+"\n")
		}
		t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "global"))
		t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(dir, "system"))
		t.Setenv("GIT_CONFIG_NOSYSTEM", "")
		hostGit(t, repo, "config", "demo.value", "local")
		for _, scope := range []string{"--system", "--local", "--global"} {
			check(t, repo, "config", scope, "--get", "demo.value")
			check(t, repo, "config", scope, "--get", "demo.missing")
		}
		check(t, repo, "config", "--get", "demo.value")
		check(t, repo, "config", "--get", "demo.missing")
	})
}
