package git

import (
	"path/filepath"
	"testing"
)

func TestLogGraphParity(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GIT_AUTHOR_DATE", "2020-01-02T03:04:05+05:30")
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-02T03:04:05+05:30")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "none"))
	run := func(a ...string) { hostGit(t, dir, a...) }
	commit := func(msg string) { run("commit", "-qm", msg, "--allow-empty") }
	check := func() {
		for _, args := range [][]string{
			{"log", "--no-merges", "--format=%h"}, {"log", "--format=%s", "--no-merges", "-2"},
			{"log", "--format=%h %s %ar %ah"}, {"log", "--date=short"}, {"log", "--graph", "--oneline"}, {"log", "--graph", "--all", "--decorate", "--oneline"},
			{"log", "--graph", "--all", "--decorate"}, {"log", "--graph", "--oneline", "--decorate", "-1"},
			{"log", "--graph", "--format=%h%d %s", "--all"}, {"log", "--graph", "--pretty=format:%s", "--all"},
			{"log", "--decorate", "--oneline", "-1"}, {"log", "--format=%d|%D", "-1"},
		} {
			compareLog(t, dir, args...)
		}
	}
	run("init", "-qb", "main")
	commit("base")
	check()
	run("branch", "topic")
	commit("first")
	run("checkout", "-q", "topic")
	commit("side")
	run("checkout", "-q", "main")
	check()
	run("merge", "-qm", "merged", "--no-ff", "topic")
	run("branch", "also")
	run("tag", "-a", "release", "-m", "tag")
	check()
	commit("tip")
	check()
}
