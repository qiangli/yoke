package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLimitedHookRun(t *testing.T) {
	for value, want := range map[string]bool{"": false, "1": false, "/usr/bin/git": false, "refused in a run with limits": true} {
		t.Setenv(HostFallbackEnv, value)
		if limitedHookRun() != want {
			t.Fatal("wrong classification", value)
		}
	}
}

func installRecordingHooks(t *testing.T, path string, names []string, fail string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		script := `#!/bin/sh
set -eu
name=${0##*/}
printf '%s|%s|%s|%s|%s|%s|%s\n' "$name" "$*" "${GIT_DIR-unset}" "${GIT_INDEX_FILE-unset}" "${GIT_PREFIX-unset}" "${GIT_EDITOR-unset}" "${GIT_REFLOG_ACTION-unset}" >> trace
cat >> trace
case "$name" in pre-commit|prepare-commit-msg|commit-msg|post-commit|post-rewrite)
printf '%s|%s|%s|%s|%s\n' "$0" "${GIT_AUTHOR_NAME-}" "${GIT_AUTHOR_EMAIL-}" "${GIT_AUTHOR_DATE-}" "$(git config user.name)" >> trace ;; esac
case "$name" in
pre-commit) echo formatted > hello.txt; git add hello.txt ;;
prepare-commit-msg|commit-msg)
  if test "$name" = commit-msg; then echo edited >> "$1"; fi
  echo "$name" > late; git add late
  if test "$1" = .git/MERGE_MSG; then
    for f in MERGE_HEAD MERGE_MODE HEAD.lock ORIG_HEAD.lock; do test ! -e ".git/$f" || echo "$f" >> trace; done
  fi ;;
pre-merge-commit) echo merge > early; git add early ;;
esac
`
		if name == fail {
			script += "exit 7\n"
		}
		if err := os.WriteFile(filepath.Join(path, name), []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRepositoryHooksMatchGit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		fail   string
		linked bool
	}{
		{"commit", []string{"commit", "-m", "test"}, "", false},
		{"all", []string{"commit", "-a", "-m", "test"}, "", false},
		{"partial", []string{"commit", "-m", "test", "hello.txt"}, "", false},
		{"rejected", []string{"commit", "-m", "test"}, "pre-commit", false},
		{"reject-all", []string{"commit", "-a", "-m", "test"}, "commit-msg", false},
		{"reject-partial", []string{"commit", "-m", "test", "hello.txt"}, "prepare-commit-msg", false},
		{"no-verify", []string{"commit", "--no-verify", "-m", "test"}, "post-commit", false},
		{"amend", []string{"commit", "--amend", "--no-edit"}, "", false},
		{"linked", []string{"commit", "-m", "test"}, "", true},
		{"checkout", []string{"checkout", "-b", "topic"}, "post-checkout", false},
		{"checkout-path", []string{"checkout", "--", "hello.txt"}, "", false},
		{"divergent", []string{"merge", "--no-edit", "side"}, "", false},
		{"merge", []string{"merge", "--no-ff", "--no-edit", "side"}, "", false},
		{"reject-merge", []string{"merge", "--no-ff", "--no-edit", "side"}, "pre-merge-commit", false},
		{"resume-merge", []string{"merge", "--no-ff", "--no-edit", "side"}, "commit-msg", false},
		{"reject-merge-message", []string{"merge", "--no-ff", "--no-edit", "side"}, "commit-msg", false},
		{"merge-no-verify", []string{"merge", "--no-ff", "--no-verify", "side"}, "pre-merge-commit", false},
		{"fast-forward", []string{"merge", "side"}, "post-merge", false},
		{"worktree-add", []string{"worktree", "add", "--detach", "linked"}, "post-checkout", false},
		{"reject-checkout-path", []string{"checkout", "--", "hello.txt"}, "post-checkout", false},
		{"push", []string{"push", "origin", "master"}, "", false},
		{"non-ff-push", []string{"push", "origin", "master"}, "", false},
		{"typed-pull", []string{"pull", "origin", "master"}, "", false},
		{"typed-push", []string{"push", "origin", "master"}, "", false},
		{"push-head", []string{"push", "origin", "HEAD:refs/heads/other"}, "", false},
		{"delete", []string{"push", "--delete", "origin", "other"}, "", false},
		{"reject-push", []string{"push", "origin", "master"}, "pre-push", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GIT_AUTHOR_DATE", "1710000000 +0000")
			t.Setenv("GIT_COMMITTER_DATE", "1710000000 +0000")
			seed := safetyRepo(t)
			var before []string
			for _, native := range []bool{false, true} {
				dir := t.TempDir()
				mustRealGit(t, seed, "clone", "-q", seed, dir)
				main := dir
				mustRealGit(t, dir, "config", "user.name", "A")
				mustRealGit(t, dir, "config", "user.email", "a@b")
				if tc.linked {
					dir = filepath.Join(t.TempDir(), "linked")
					mustRealGit(t, main, "worktree", "add", "-qb", "linked", dir)
				}
				names := append(append([]string{}, commitHooks...), "post-rewrite")
				switch tc.args[0] {
				case "checkout", "worktree":
					names = []string{"post-checkout"}
				case "pull":
					names = []string{"post-merge"}
					origin := filepath.Join(t.TempDir(), "origin")
					mustRealGit(t, dir, "clone", "-q", seed, origin)
					mustRealGit(t, dir, "remote", "set-url", "origin", origin)
					write(t, origin, "advance", "advance")
					mustRealGit(t, origin, "add", "advance")
					mustRealGit(t, origin, "-c", "user.name=A", "-c", "user.email=a@b", "commit", "-qm", "advance")
				case "merge":
					names = []string{"pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-merge"}
					mustRealGit(t, dir, "checkout", "-qb", "side")
					write(t, dir, "new", "new")
					mustRealGit(t, dir, "add", "new")
					mustRealGit(t, dir, "commit", "-qm", "side")
					mustRealGit(t, dir, "checkout", "-q", "master")
					if tc.name == "divergent" {
						write(t, dir, "ours", "different")
						mustRealGit(t, dir, "add", "ours")
						mustRealGit(t, dir, "commit", "-qm", "ours")
					}
				case "push":
					names = []string{"pre-push"}
					bare := filepath.Join(dir, "remote.git")
					mustRealGit(t, dir, "init", "--bare", "-q", bare)
					mustRealGit(t, dir, "remote", "set-url", "origin", "remote.git")
					if tc.name == "non-ff-push" {
						mustRealGit(t, dir, "commit", "--allow-empty", "-qm", "remote")
						mustRealGit(t, dir, "push", "origin", "master")
						mustRealGit(t, dir, "reset", "--hard", "HEAD^")
					}
					if tc.name == "delete" {
						mustRealGit(t, dir, "push", "origin", "HEAD:refs/heads/other")
					}
				default:
					write(t, dir, "hello.txt", "staged\n")
					mustRealGit(t, dir, "add", "hello.txt")
					write(t, dir, "hello.txt", "working\n")
				}
				installRecordingHooks(t, filepath.Join(main, ".git", "hooks"), names, tc.fail)
				args := tc.args
				if args[0] == "commit" {
					args = append([]string{"-c", "user.name=O'Neil"}, args...)
				}
				code := 0
				if native && tc.name == "typed-pull" {
					_, e := Pull(PullOptions{RepoPath: dir, Remote: "origin", Branch: "master", RunHooks: true})
					if e != nil {
						t.Fatal(e)
					}
				} else if native && tc.name == "typed-push" {
					_, e := Push(PushOptions{RepoPath: dir, Remote: "origin", Branch: "master", RunHooks: true})
					if e != nil {
						t.Fatal(e)
					}
				} else if native {
					r := safetyExec(t, dir, args...)
					code = r.ExitCode
				} else {
					cmd := exec.Command("git", args...)
					cmd.Dir = dir
					if err := cmd.Run(); err != nil {
						code = cmd.ProcessState.ExitCode()
					}
				}
				if tc.name == "resume-merge" {
					if code != 1 {
						t.Fatal("merge unexpectedly succeeded")
					}
					if e := os.Remove(filepath.Join(main, ".git", "hooks", "commit-msg")); e != nil {
						t.Fatal(e)
					}
					if native {
						code = safetyExec(t, dir, "commit", "--no-edit").ExitCode
					} else {
						mustRealGit(t, dir, "commit", "--no-edit")
						code = 0
					}
				}
				traceRoot := dir
				if tc.args[0] == "worktree" {
					traceRoot = filepath.Join(dir, "linked")
				}
				b, err := os.ReadFile(filepath.Join(traceRoot, "trace"))
				if err != nil {
					t.Fatal(err)
				}
				physical, _ := filepath.EvalSymlinks(main)
				trace := strings.ReplaceAll(string(b), physical, "<main>")
				trace = strings.ReplaceAll(trace, main, "<main>")
				trace = regexp.MustCompile(`next-index-[0-9]+`).ReplaceAllString(trace, "next-index-N")
				got := []string{strconv.Itoa(code), trace, mustRealGit(t, dir, "log", "-1", "--format=%T %B"), mustRealGit(t, dir, "diff", "--cached"), mustRealGit(t, dir, "diff")}
				if tc.args[0] == "push" {
					got = append(got, mustRealGit(t, filepath.Join(dir, "remote.git"), "for-each-ref", "--format=%(refname) %(objectname)"))
				} else {
					got = append(got, "")
				}
				if tc.args[0] == "merge" {
					var state strings.Builder
					for _, f := range []string{"MERGE_HEAD", "MERGE_MODE", "MERGE_MSG", "ORIG_HEAD"} {
						data, e := os.ReadFile(filepath.Join(main, ".git", f))
						if e == nil {
							state.WriteString(f + string(data))
						} else if !os.IsNotExist(e) {
							t.Fatal(e)
						}
					}
					got = append(got, state.String())
				}
				if !native {
					before = got
					continue
				}
				for i := range got {
					if got[i] != before[i] {
						t.Errorf("got %q want %q: native %s differs from git", got[i], before[i], []string{"exit status", "hook protocol", "commit", "staged diff", "worktree diff", "remote refs", "merge state"}[i])
					}
				}
			}
		})
	}
}

func TestHookLookupAndLimits(t *testing.T) {
	for _, scope := range []string{"local", "global", "home"} {
		t.Run(scope, func(t *testing.T) {
			dir := safetyRepo(t)
			hookPath := "tools/hooks"
			configScope := "--local"
			path := filepath.Join(dir, hookPath)
			if scope != "local" {
				configScope = "--global"
			}
			if scope == "home" {
				hookPath = "~/hooks"
				path = filepath.Join(os.Getenv("HOME"), "hooks")
			}
			mustRealGit(t, dir, "config", configScope, "core.hooksPath", hookPath)
			installRecordingHooks(t, path, []string{"pre-commit"}, "")
			sub := filepath.Join(dir, "sub")
			if err := os.Mkdir(sub, 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv(HostFallbackEnv, "refused in a run with limits")
			res := safetyExec(t, sub, "commit", "--allow-empty", "-m", "limited")
			if res.ExitCode == 0 {
				t.Fatal("limited run accepted hook")
			}
			if _, err := os.Stat(filepath.Join(dir, "trace")); !os.IsNotExist(err) {
				t.Fatal("hook ran in limited command")
			}
			t.Setenv(HostFallbackEnv, "")
			res = safetyExec(t, sub, "commit", "--allow-empty", "-m", "unlimited")
			trace, e := os.ReadFile(filepath.Join(dir, "trace"))
			if e != nil || res.ExitCode != 0 || !strings.Contains(string(trace), "|sub/|") {
				t.Fatal("hook did not run from the root with the command prefix", e)
			}
		})
	}
}

func TestIgnoredHookHint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows hooks have no executable mode bit")
	}
	dir := safetyRepo(t)
	path := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 9\n"), 0644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-c", "user.name=A", "-c", "user.email=a@b", "commit", "--allow-empty", "-qm", "test"}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	want, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	r := safetyExec(t, dir, args...)
	if r.ExitCode != 0 || r.Stderr != string(want) {
		t.Fatalf("ignored hook diagnostic differs: %q", r.Stderr)
	}
}

func TestCloneTemplateHook(t *testing.T) {
	src := safetyRepo(t)
	template := t.TempDir()
	installRecordingHooks(t, filepath.Join(template, "hooks"), []string{"post-checkout", "pre-commit"}, "")
	t.Setenv("GIT_TEMPLATE_DIR", template)
	var traces []string
	for _, native := range []bool{false, true} {
		dst := filepath.Join(t.TempDir(), "clone")
		if native {
			if r := safetyExec(t, src, "clone", src, dst); r.ExitCode != 0 {
				t.Fatal(r)
			}
		} else {
			mustRealGit(t, src, "clone", src, dst)
		}
		if _, err := os.Stat(filepath.Join(dst, ".git", "hooks", "pre-commit")); err != nil {
			t.Fatal(err)
		}
		trace, e := os.ReadFile(filepath.Join(dst, "trace"))
		if e != nil {
			t.Fatal(e)
		}
		physical, _ := filepath.EvalSymlinks(dst)
		traces = append(traces, strings.ReplaceAll(strings.ReplaceAll(string(trace), physical, "<clone>"), dst, "<clone>"))
	}
	if traces[0] != traces[1] {
		t.Fatal("clone hook protocol differs")
	}
}

func TestHookCommitEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		changed, all bool
	}{
		{"pre stages empty", "echo new > new; git add new", false, false},
		{"pre commits staged", "git -c core.hooksPath=/dev/null commit -qm inner", true, false},
		{"clean automatic index", "echo new > new; git add new", false, true},
		{"pre resets staged", "git reset -q", true, false},
		{"pre resets automatic index", "git reset -q", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want string
			for _, native := range []bool{false, true} {
				dir := safetyRepo(t)
				mustRealGit(t, dir, "config", "user.name", "A")
				mustRealGit(t, dir, "config", "user.email", "a@b")
				if tc.changed {
					write(t, dir, "hello.txt", "changed")
					if !tc.all {
						mustRealGit(t, dir, "add", "hello.txt")
					}
				}
				hooks := filepath.Join(dir, ".git", "hooks")
				if e := os.MkdirAll(hooks, 0755); e != nil {
					t.Fatal(e)
				}
				if e := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\necho ran >> .git/count\n"+tc.script+"\n"), 0755); e != nil {
					t.Fatal(e)
				}
				args := []string{"commit", "-qm", "m"}
				if tc.all {
					args[1] = "-qam"
				}
				code := 0
				if native {
					r, e := RunExternal(t.Context(), dir, args)
					if e != nil {
						t.Fatal(e)
					}
					code = r.ExitCode
				} else {
					cmd := exec.Command("git", args...)
					cmd.Dir = dir
					if cmd.Run() != nil {
						code = cmd.ProcessState.ExitCode()
					}
				}
				got := strconv.Itoa(code) + readFile(t, dir, ".git/count") + mustRealGit(t, dir, "log", "-1", "--format=%s %T") + mustRealGit(t, dir, "status", "--porcelain")
				if !native {
					want = got
				} else if got != want {
					t.Fatalf("got %q want %q", got, want)
				}
			}
		})
	}
}

func TestHookLiveOutput(t *testing.T) {
	if os.Getenv("YOKE_TEST_HOOK_CHILD") == "1" {
		r := safetyExec(t, ".", "commit", "--allow-empty", "-qm", "live")
		if r.ExitCode != 0 {
			t.Fatal(r)
		}
		return
	}
	for _, native := range []bool{false, true} {
		dir := safetyRepo(t)
		mustRealGit(t, dir, "config", "user.name", "A")
		mustRealGit(t, dir, "config", "user.email", "a@b")
		hooks := filepath.Join(dir, ".git", "hooks")
		if e := os.MkdirAll(hooks, 0755); e != nil {
			t.Fatal(e)
		}
		// The hook must see its own output immediately. A descendant keeps stderr
		// open until the command returns, with a bounded wait on failure.
		script := "#!/bin/sh\necho ready >&2\ngrep -q ready .git/output || touch .git/output-delayed\n(i=0; while test ! -e .git/returned && test $i -lt 100; do sleep .05; i=$((i+1)); done; test -e .git/returned || touch .git/timed-out; touch .git/done) &\n"
		if e := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte(script), 0755); e != nil {
			t.Fatal(e)
		}
		cmd := exec.Command("git", "commit", "--allow-empty", "-qm", "live")
		if native {
			exe, e := os.Executable()
			if e != nil {
				t.Fatal(e)
			}
			cmd = exec.Command(exe, "-test.run=^TestHookLiveOutput$")
			cmd.Env = append(os.Environ(), "YOKE_TEST_HOOK_CHILD=1", "GORACE=atexit_sleep_ms=0")
		}
		cmd.Dir = dir
		out, e := os.Create(filepath.Join(dir, ".git", "output"))
		if e != nil {
			t.Fatal(e)
		}
		cmd.Stderr = out
		e = cmd.Run()
		out.Close()
		write(t, dir, ".git/returned", "")
		if e != nil {
			t.Fatal(e)
		}
		deadline := time.Now().Add(8 * time.Second)
		for {
			if _, e := os.Stat(filepath.Join(dir, ".git", "done")); e == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("background child did not finish")
			}
			time.Sleep(20 * time.Millisecond)
		}
		if _, e := os.Stat(filepath.Join(dir, ".git", "output-delayed")); !os.IsNotExist(e) {
			t.Error("hook output arrived late")
		}
		if _, e := os.Stat(filepath.Join(dir, ".git", "timed-out")); !os.IsNotExist(e) {
			t.Error("command waited for hook descendant")
		}
	}
}

func TestInternalCheckoutHooks(t *testing.T) {
	dir := safetyRepo(t)
	installRecordingHooks(t, filepath.Join(dir, ".git", "hooks"), []string{"post-checkout"}, "")
	mustRealGit(t, dir, "checkout", "--", "hello.txt")
	if _, e := os.Stat(filepath.Join(dir, "trace")); e != nil {
		t.Fatal(e)
	}
	if e := os.Remove(filepath.Join(dir, "trace")); e != nil {
		t.Fatal(e)
	}
	_, _ = CheckoutArgs(dir, []string{"--", "hello.txt"})
	_, _ = RunCheckedExternal(t.Context(), dir, []string{"checkout", "--", "hello.txt"})
	if _, e := os.Stat(filepath.Join(dir, "trace")); !os.IsNotExist(e) {
		t.Fatal("internal checkout ran hook")
	}
}

func TestHookDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires Unix directory execute permissions")
	}
	dir := safetyRepo(t)
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks", "pre-commit"), 0755); err != nil {
		t.Fatal(err)
	}
	args := []string{"-c", "user.name=T", "-c", "user.email=t@e", "commit", "--allow-empty", "-qm", "test"}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	_ = cmd.Run()
	if got := safetyExec(t, dir, args...).ExitCode; got != cmd.ProcessState.ExitCode() {
		t.Fatalf("exit %d, git %d", got, cmd.ProcessState.ExitCode())
	}
}
