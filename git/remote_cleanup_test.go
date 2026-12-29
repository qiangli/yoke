package git

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func cleanupClone(t *testing.T, source string, packed bool) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "copy")
	runHostApply(t, source, "clone", "-q", source, d)
	runHostApply(t, d, "remote", "add", "backup", source)
	runHostApply(t, d, "fetch", "-q", "backup")
	runHostApply(t, d, "checkout", "-qb", "work/current", "--track", "origin/master")
	for _, kv := range [][2]string{{"branch.work/current.rebase", "true"}, {"branch.work/current.pushRemote", "backup"}, {"branch.other.pushRemote", "origin"}, {"remote.pushDefault", "origin"}} {
		runHostApply(t, d, "config", kv[0], kv[1])
	}
	runHostApply(t, d, "branch", "old/topic")
	runHostApply(t, d, "tag", "local")
	runHostApply(t, d, "update-ref", "refs/remotes/origin/old/topic", "HEAD")
	if packed {
		runHostApply(t, d, "pack-refs", "--all", "--prune")
	}
	return d
}

func compareCleanup(t *testing.T, got, want string) {
	t.Helper()
	for _, args := range [][]string{{"for-each-ref", "--format=%(refname) %(symref) %(objectname) %(upstream)"}, {"symbolic-ref", "HEAD"}, {"config", "--local", "--list"}} {
		a, b := runHostApply(t, got, args...), runHostApply(t, want, args...)
		if a != b {
			t.Errorf("%v got %s want %s", args, a, b)
		}
	}
	for _, name := range []string{"origin/HEAD", "origin/master", "origin/old/topic", "backup/master"} {
		log := filepath.Join(".git", "logs", "refs", "remotes", name)
		_, a := os.Stat(filepath.Join(got, log))
		_, b := os.Stat(filepath.Join(want, log))
		if os.IsNotExist(a) != os.IsNotExist(b) {
			t.Errorf("reflog %s: got %v want %v", name, a, b)
		}
	}
}

func TestRemoteRemoveTracking(t *testing.T) {
	src := setupTestRepo(t)
	for _, mode := range []string{"remove", "rm", "typed"} {
		t.Run(mode, func(t *testing.T) {
			got, want := cleanupClone(t, src, mode != "remove"), cleanupClone(t, src, mode != "remove")
			runHostApply(t, want, "remote", "remove", "origin")
			if mode == "typed" {
				if _, err := RemoteRemove(got, "origin"); err != nil {
					t.Fatal(err)
				}
			} else if r, err := Exec(t.Context(), got, []string{"remote", mode, "origin"}); err != nil || r.ExitCode != 0 {
				t.Fatal(r, err)
			}
			compareCleanup(t, got, want)
			if r, err := Exec(t.Context(), got, []string{"remote", "add", "origin", src}); err != nil || r.ExitCode != 0 {
				t.Fatal(r, err)
			}
		})
	}
}

func TestFetchPruneTracking(t *testing.T) {
	src := setupTestRepo(t)
	for _, mode := range []string{"--prune", "-p", "fetch.prune", "remote.origin.prune", "override", "limited", "tags", "explicit", "mapped", "command", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			got, want := cleanupClone(t, src, mode != "-p"), cleanupClone(t, src, mode != "-p")
			args := []string{"fetch"}
			for _, d := range []string{got, want} {
				switch mode {
				case "disabled":
					runHostApply(t, d, "config", "remote.origin.prune", "true")
				case "mapped":
					runHostApply(t, d, "config", "remote.origin.fetch", "+refs/heads/archive/*:refs/remotes/origin/old/*")
					runHostApply(t, d, "update-ref", "refs/remotes/origin/untouched", "HEAD")
				case "override":
					runHostApply(t, d, "config", "fetch.prune", "true")
					runHostApply(t, d, "config", "remote.origin.prune", "false")
				case "limited":
					runHostApply(t, d, "config", "remote.origin.fetch", "+refs/heads/master:refs/remotes/origin/master")
				case "tags":
					runHostApply(t, d, "config", "--add", "remote.origin.fetch", "+refs/tags/*:refs/tags/*")
				default:
					if strings.HasSuffix(mode, ".prune") {
						runHostApply(t, d, "config", mode, "true")
					}
				}
			}
			switch mode {
			case "--prune", "-p":
				args = append(args, mode)
			case "command":
				args = append(args, "-p", "origin", "+refs/heads/*:refs/remotes/origin/*")
			case "disabled":
				args = append(args, "--no-prune")
			case "limited", "tags", "mapped":
				args = append(args, "-p")
			case "explicit":
				args = append(args, "-p", "origin", "master")
			}
			runHostApply(t, want, args...)
			if r, err := Exec(t.Context(), got, args); err != nil || r.ExitCode != 0 {
				t.Fatal(r, err)
			}
			compareCleanup(t, got, want)
		})
	}
}

func TestRemoteCleanupFailure(t *testing.T) {
	src := setupTestRepo(t)
	for _, mode := range []string{"elsewhere", "locked", "fetch-head", "all"} {
		t.Run(mode, func(t *testing.T) {
			d := cleanupClone(t, src, true)
			args := []string{"remote", "remove", "origin"}
			switch mode {
			case "elsewhere":
				runHostApply(t, d, "config", "remote.origin.fetch", "+refs/heads/*:refs/heads/*")
			case "locked":
				lastWrite(t, d, ".git/refs/remotes/origin/master.lock", "held")
			case "fetch-head":
				p := filepath.Join(d, ".git", "FETCH_HEAD")
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(p, 0755); err != nil {
					t.Fatal(err)
				}
				args = []string{"fetch", "--prune"}
			case "all":
				runHostApply(t, d, "remote", "add", "missing", filepath.Join(d, "absent"))
				args = []string{"fetch", "--all", "-p"}
			}
			config := runHostApply(t, d, "config", "--local", "--list")
			refs := runHostApply(t, d, "for-each-ref")
			if r, err := Exec(t.Context(), d, args); err == nil && r.ExitCode == 0 {
				t.Fatal("unexpected success")
			}
			if runHostApply(t, d, "config", "--local", "--list") != config {
				t.Fatal("changed config")
			}
			if mode == "locked" {
				if _, err := os.Stat(filepath.Join(d, ".git", "refs", "remotes", "origin", "HEAD")); !os.IsNotExist(err) {
					t.Fatal("HEAD should go first")
				}
				if err := os.Remove(filepath.Join(d, ".git", "refs", "remotes", "origin", "master.lock")); err != nil {
					t.Fatal(err)
				}
				if _, err := RemoteRemove(d, "origin"); err != nil {
					t.Fatal(err)
				}
			} else if runHostApply(t, d, "for-each-ref") != refs {
				t.Fatal("changed refs")
			}
		})
	}
}

func TestRemoveMultipleUpstreamMerges(t *testing.T) {
	d := cleanupClone(t, setupTestRepo(t), false)
	runHostApply(t, d, "config", "--add", "branch.work/current.merge", "refs/heads/second")
	if _, err := RemoteRemove(d, "origin"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(runHostApply(t, d, "config", "--local", "--list"), "branch.work/current.merge=") {
		t.Fatal("left upstream merge settings")
	}
}
