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
	for _, mode := range []string{"--prune", "-p", "named", "fetch.prune", "remote.origin.prune", "override", "limited", "tags", "explicit", "mapped", "command", "disabled"} {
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
			case "named":
				args = append(args, "--prune", "origin")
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
	for _, mode := range []string{"elsewhere", "negative-hook", "locked", "fetch-head", "all"} {
		t.Run(mode, func(t *testing.T) {
			d := cleanupClone(t, src, true)
			args := []string{"remote", "remove", "origin"}
			ctx := t.Context()
			switch mode {
			case "negative-hook":
				ctx = WithHookLimit(ctx)
				hooks := t.TempDir()
				runHostApply(t, d, "config", "--add", "remote.origin.fetch", "^refs/heads/feat")
				runHostApply(t, d, "config", "core.hooksPath", hooks)
				if err := os.WriteFile(filepath.Join(hooks, "reference-transaction"), []byte("#!/bin/sh\nexit 1\n"), 0755); err != nil {
					t.Fatal(err)
				}
				if _, err := RemoteRemove(d, "origin"); err == nil || !strings.Contains(err.Error(), "reference-transaction") {
					t.Fatalf("missing hook refusal: %v", err)
				}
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
			if r, err := Exec(ctx, d, args); err == nil && r.ExitCode == 0 {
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
	src := setupTestRepo(t)
	got, want := cleanupClone(t, src, false), cleanupClone(t, src, false)
	for _, d := range []string{got, want} {
		runHostApply(t, d, "config", "--add", "branch.work/current.merge", "refs/heads/second")
	}
	runHostApply(t, want, "remote", "remove", "origin")
	if _, err := RemoteRemove(got, "origin"); err != nil {
		t.Fatal(err)
	}
	compareCleanup(t, got, want)
}

func TestRemoteRemoveFetchScope(t *testing.T) {
	src := setupTestRepo(t)
	runHostApply(t, src, "branch", "feat")
	for _, mode := range []string{"single", "narrow", "none", "negative", "continued", "mapped", "typed"} {
		t.Run(mode, func(t *testing.T) {
			clone := func() string {
				d := filepath.Join(t.TempDir(), "copy")
				runHostApply(t, src, "clone", "-q", "--single-branch", "-b", "master", src, d)
				runHostApply(t, d, "fetch", "-q", "origin", "feat:refs/remotes/origin/feat")
				if mode != "single" {
					runHostApply(t, d, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/master")
				}
				switch mode {
				case "none":
					runHostApply(t, d, "config", "--unset-all", "remote.origin.fetch")
				case "continued":
					runHostApply(t, d, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
					path := filepath.Join(d, ".git", "config")
					data, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, append(data, []byte("[remote \"origin\"]\nfetch = ^refs/heads/fe\\\nat\n")...), 0644); err != nil {
						t.Fatal(err)
					}
				case "negative", "typed":
					runHostApply(t, d, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
					runHostApply(t, d, "config", "--add", "remote.origin.fetch", "^refs/heads/feat")
				case "mapped":
					runHostApply(t, d, "config", "--add", "remote.origin.fetch", "+refs/heads/topic/*:refs/remotes/origin/f*")
					runHostApply(t, d, "config", "--add", "remote.origin.fetch", "^refs/heads/topic/e*")
				}
				runHostApply(t, d, "pack-refs", "--all", "--prune")
				return d
			}
			got, want := clone(), clone()
			output := runHostApply(t, want, "remote", "remove", "origin")
			if mode == "typed" {
				if _, err := RemoteRemove(got, "origin"); err != nil {
					t.Fatal(err)
				}
			} else if r, err := Exec(WithHookLimit(t.Context()), got, []string{"remote", "remove", "origin"}); err != nil || r.ExitCode != 0 || r.Stdout+r.Stderr != output {
				t.Fatal(r, err, output)
			}
			compareCleanup(t, got, want)
			// for-each-ref omits dangling symbolic refs.
			for _, path := range []string{"refs/remotes/origin/HEAD", "logs/refs/remotes/origin/feat"} {
				a, ae := os.ReadFile(filepath.Join(got, ".git", path))
				b, be := os.ReadFile(filepath.Join(want, ".git", path))
				if os.IsNotExist(ae) != os.IsNotExist(be) || (strings.HasSuffix(path, "/HEAD") && string(a) != string(b)) {
					t.Errorf("%s differs from host Git (read errors %v, %v)", path, ae, be)
				}
			}
		})
	}
}

func TestRemoteRemoveRepeatedPush(t *testing.T) {
	src := setupTestRepo(t)
	for _, first := range []string{"backup", "origin"} {
		t.Run(first, func(t *testing.T) {
			got, want := cleanupClone(t, src, false), cleanupClone(t, src, false)
			keys := []string{"branch.work/current.pushRemote", "remote.pushDefault"}
			for _, d := range []string{got, want} {
				for _, key := range keys {
					runHostApply(t, d, "config", key, first)
					runHostApply(t, d, "config", "--add", key, map[string]string{"backup": "origin", "origin": "backup"}[first])
				}
			}
			// Git can warn and leave both values. Apply the requested per-value
			// cleanup to the control, keeping every unrelated value intact.
			runHostApply(t, want, "remote", "remove", "origin")
			for _, key := range keys {
				if strings.Contains(runHostApply(t, want, "config", "--get-all", key), "origin") {
					runHostApply(t, want, "config", "--unset-all", key, "^origin$")
				}
			}
			if _, err := RemoteRemove(got, "origin"); err != nil {
				t.Fatal(err)
			}
			compareCleanup(t, got, want)
		})
	}
}

func TestRemoteRemoveContinued(t *testing.T) {
	src := setupTestRepo(t)
	got, want := cleanupClone(t, src, false), cleanupClone(t, src, false)
	for _, d := range []string{got, want} {
		runHostApply(t, d, "config", "--unset-all", "remote.origin.fetch")
		runHostApply(t, d, "config", "--unset-all", "remote.pushDefault")
		path := filepath.Join(d, ".git", "config")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, []byte("[remote \"origin\"]\nfetch = +refs/heads/master:refs/remotes/origin/\\\nmaster\n"+
			"[branch \"continued\"]\nremote = ori\\\ngin\nmerge = refs/heads/ma\\\nster\npushRemote = \"ori\\\ngin\" ; note\n"+
			"[remote]\npushDefault = ori\\\r\ngin\n"+
			"[test]\nquoted = \"one #\\\ntwo;\\\nthree\"\ncomment = value # ignored\\\nnext = other\nliteral = end\\\\\n")...)
		if err := os.WriteFile(path, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"remote.origin.fetch", "branch.continued.pushRemote", "branch.continued.remote", "branch.continued.merge", "remote.pushDefault", "test.quoted", "test.comment", "test.next", "test.literal"} {
		wantValue := runHostApply(t, want, "config", "--get", key)
		if res, err := Exec(t.Context(), got, []string{"config", "--get", key}); err != nil || res.Stdout != wantValue {
			t.Errorf("%s: %+v %v want %q", key, res, err, wantValue)
		}
	}
	runHostApply(t, want, "remote", "remove", "origin")
	if _, err := RemoteRemove(got, "origin"); err != nil {
		t.Fatal(err)
	}
	compareCleanup(t, got, want)
}

func TestRemoteRemoveRepeatedRemote(t *testing.T) {
	src := setupTestRepo(t)
	for _, first := range []string{"backup", "origin"} {
		t.Run(first, func(t *testing.T) {
			got, want := cleanupClone(t, src, false), cleanupClone(t, src, false)
			for _, d := range []string{got, want} {
				runHostApply(t, d, "config", "branch.work/current.remote", first)
				runHostApply(t, d, "config", "--add", "branch.work/current.remote", map[string]string{"backup": "origin", "origin": "backup"}[first])
			}
			runHostApply(t, want, "remote", "remove", "origin")
			if _, err := RemoteRemove(got, "origin"); err != nil {
				t.Fatal(err)
			}
			compareCleanup(t, got, want)
		})
	}
}
