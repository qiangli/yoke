package weave

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func hook4Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("host git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func hook4File(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0755); err != nil {
		t.Fatal(err)
	}
}

func TestGitScopeWorkerSkipsIndexHook(t *testing.T) {
	root := t.TempDir()
	hook4Git(t, root, "init", "-q")
	hook4Git(t, root, "config", "user.name", "Test")
	hook4Git(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "file"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	hook4Git(t, root, "add", "file")
	hook4Git(t, root, "commit", "-qm", "base")
	worker := filepath.Join(t.TempDir(), "worker")
	if out, err := workspaceGit("clone", "-q", "--local", root, worker).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v: %s", err, out)
	}
	mark := filepath.Join(t.TempDir(), "mark")
	hooks := t.TempDir()
	hook4File(t, hooks, "post-index-change", "echo fired >> '"+mark+"'")
	hook4Git(t, worker, "config", "core.hooksPath", hooks)
	if err := os.WriteFile(filepath.Join(worker, "file"), []byte("worker\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status", "--porcelain"}, {"add", "file"}} {
		if out, err := workspaceGit(append([]string{"-C", worker}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("worker git %v: %v: %s", args, err, out)
		}
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatalf("worker git ran post-index-change: %v", err)
	}
	if out, err := personGit("-C", worker, "add", "file").CombinedOutput(); err != nil {
		t.Fatalf("ordinary git add: %v: %s", err, out)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("ordinary git did not run post-index-change: %v", err)
	}
}

func TestPushWorkspaceUsesOriginalHooks(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "git-hooks", true: "hooksPath"}[configured], func(t *testing.T) {
			root := t.TempDir()
			hook4Git(t, root, "init", "-q")
			hook4Git(t, root, "config", "user.name", "Test")
			hook4Git(t, root, "config", "user.email", "test@example.invalid")
			hook4Git(t, root, "commit", "--allow-empty", "-qm", "base")
			worker := filepath.Join(t.TempDir(), "worker")
			if out, err := workspaceGit("clone", "-q", "--local", root, worker).CombinedOutput(); err != nil {
				t.Fatalf("clone: %v: %s", err, out)
			}
			bare := filepath.Join(t.TempDir(), "remote.git")
			hook4Git(t, root, "init", "--bare", "-q", bare)
			hook4Git(t, root, "remote", "add", "origin", bare)
			mark := filepath.Join(t.TempDir(), "push-mark")
			cloneMark := filepath.Join(t.TempDir(), "clone-hook-mark")
			hook4File(t, filepath.Join(worker, ".git", "hooks"), "pre-push", "echo clone >> '"+cloneMark+"'; exit 9")
			hooks := filepath.Join(root, ".git", "hooks")
			if configured {
				hooks = filepath.Join(root, "project-hooks")
				hook4Git(t, root, "config", "core.hooksPath", "project-hooks")
			}
			if err := os.WriteFile(filepath.Join(root, "original-only"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			hook4File(t, hooks, "pre-push", `top=$(git rev-parse --show-toplevel) || exit 9
[ ! -e "$top/original-only" ] || exit 9
printf '%s\n' "$top" > `+shellQuote(mark)+"; echo planted refusal >&2; exit 7")
			_, err := pushWorkspaceWithPersonHooks(root, worker, "saved")
			if err == nil || !strings.Contains(err.Error(), "planted refusal") {
				t.Fatalf("push error = %v", err)
			}
			got, err := os.ReadFile(mark)
			want := hook4Git(t, worker, "rev-parse", "--show-toplevel")
			if err != nil || strings.TrimSpace(string(got)) != want {
				t.Fatalf("pre-push top-level = %q, want %q: %v", got, want, err)
			}
			if _, err := os.Stat(cloneMark); !os.IsNotExist(err) {
				t.Fatalf("clone hook ran instead of original hook: %v", err)
			}
			cmd := exec.Command("/usr/bin/git", "-C", bare, "show-ref", "--verify", "refs/heads/saved")
			if err := cmd.Run(); err == nil {
				t.Fatal("refused push reached remote")
			}
		})
	}
}

func TestPersonPullHonorsPreMergeHook(t *testing.T) {
	hostCode := -1
	for _, runner := range []string{"/usr/bin/git", "weave"} {
		t.Run(runner, func(t *testing.T) {
			root := t.TempDir()
			hook4Git(t, root, "init", "-q", "-b", "main")
			hook4Git(t, root, "config", "user.name", "Test")
			hook4Git(t, root, "config", "user.email", "test@example.invalid")
			hook4Git(t, root, "commit", "--allow-empty", "-qm", "base")
			base := hook4Git(t, root, "rev-parse", "HEAD")
			hook4Git(t, root, "checkout", "-qb", "topic")
			hook4Git(t, root, "commit", "--allow-empty", "-qm", "topic")
			hook4Git(t, root, "checkout", "-q", "main")
			mark := filepath.Join(t.TempDir(), "merge-mark")
			hook4File(t, filepath.Join(root, ".git", "hooks"), "pre-merge-commit", "echo reached >> '"+mark+"'; echo merge refusal >&2; exit 7")
			args := []string{"-C", root, "pull", "--no-rebase", "--no-ff", ".", "topic"}
			var cmd *exec.Cmd
			if runner == "weave" {
				cmd = personGit(args...)
			} else {
				cmd = exec.Command("/usr/bin/git", args...)
			}
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "merge refusal") {
				t.Fatalf("pull = %v: %s", err, out)
			}
			exit, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatalf("pull error has no exit status: %v", err)
			}
			if runner == "weave" && exit.ExitCode() != hostCode {
				t.Fatalf("weave exit %d, host git exit %d", exit.ExitCode(), hostCode)
			}
			if runner != "weave" {
				hostCode = exit.ExitCode()
			}
			if _, err := os.Stat(mark); err != nil {
				t.Fatalf("pre-merge-commit did not run: %v", err)
			}
			if got := hook4Git(t, root, "rev-parse", "HEAD"); got != base {
				t.Fatalf("refused pull moved HEAD: %s to %s", base, got)
			}
		})
	}
}

func TestWeavePullRefusedByPreMergeHook(t *testing.T) {
	root, queueDir := weaveReviewFixture(t, "true", true)
	t.Chdir(root)
	q, err := loadWeaveQueue(queueDir)
	if err != nil {
		t.Fatal(err)
	}
	worker := findWeaveItem(q, 1).Workspace
	personHead := hook4Git(t, root, "rev-parse", "HEAD")
	workerHead := hook4Git(t, worker, "rev-parse", "HEAD")
	mark := filepath.Join(t.TempDir(), "merge-mark")
	hook4File(t, filepath.Join(root, ".git", "hooks"), "pre-merge-commit", "echo reached >> '"+mark+"'; echo planted merge refusal >&2; exit 7")
	out, code := runWeave(t, "pull", "1")
	if code == 0 || !strings.Contains(out, "planted merge refusal") || !strings.Contains(out, "weave pull again") {
		t.Fatalf("weave pull exit %d: %s", code, out)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("person's pre-merge-commit did not run: %v", err)
	}
	if got := hook4Git(t, root, "rev-parse", "HEAD"); got != personHead {
		t.Fatalf("person HEAD moved: %s to %s", personHead, got)
	}
	if got := hook4Git(t, worker, "rev-parse", "HEAD"); got != workerHead {
		t.Fatalf("worker HEAD moved: %s to %s", workerHead, got)
	}
}

func TestWeavePullRefusedByCommitMessageHook(t *testing.T) {
	root, queueDir := weaveReviewFixture(t, "true", true)
	t.Chdir(root)
	q, err := loadWeaveQueue(queueDir)
	if err != nil {
		t.Fatal(err)
	}
	worker := findWeaveItem(q, 1).Workspace
	personHead := hook4Git(t, root, "rev-parse", "HEAD")
	workerHead := hook4Git(t, worker, "rev-parse", "HEAD")
	mark := filepath.Join(t.TempDir(), "message-mark")
	hook4File(t, filepath.Join(root, ".git", "hooks"), "commit-msg", "echo reached >> '"+mark+"'; echo planted message refusal >&2; exit 7")
	out, code := runWeave(t, "pull", "1")
	if code == 0 || !strings.Contains(out, "planted message refusal") || !strings.Contains(out, "weave pull again") {
		t.Fatalf("weave pull exit %d: %s", code, out)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatalf("person's commit-msg did not run: %v", err)
	}
	if got := hook4Git(t, root, "rev-parse", "HEAD"); got != personHead {
		t.Fatalf("person HEAD moved: %s to %s", personHead, got)
	}
	if got := hook4Git(t, worker, "rev-parse", "HEAD"); got != workerHead {
		t.Fatalf("worker HEAD moved: %s to %s", workerHead, got)
	}
}

func TestWorkerPrograms(t *testing.T) {
	root, ws, _, _ := saveRunFixture(t)
	remote := strings.TrimSpace(saveGit(t, ws, "remote", "get-url", "origin"))
	saveGit(t, ws, "remote", "set-url", "origin", root)
	mark := filepath.Join(t.TempDir(), "ran")
	program := filepath.Join(t.TempDir(), "program")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho ran >> "+shellQuote(mark)+"\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".gitattributes"), []byte("*.txt filter=worker diff=worker\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"core.fsmonitor", "diff.external", "diff.worker.textconv", "diff.worker.command", "filter.worker.clean", "filter.worker.smudge", "filter.worker.process", "core.sshCommand", "core.editor", "core.pager", "credential.helper", "remote.origin.receivepack", "remote.origin.uploadpack", "gpg.program", "alias.worker-test"} {
		value := program
		if key == "alias.worker-test" {
			value = "!" + program
		}
		saveGit(t, ws, "config", key, value)
	}
	// Check settings whose natural trigger would require a terminal,
	// signing key, or network connection.
	for _, key := range []string{"core.sshCommand", "core.editor", "core.pager", "credential.helper", "gpg.program", "alias.worker-test", "filter.worker.process", "diff.worker.textconv"} {
		out, err := workspaceGit("-C", ws, "config", "--get", key).Output()
		if err != nil || strings.Contains(string(out), program) {
			t.Errorf("worker setting still active: %s", key)
		}
	}
	for _, args := range [][]string{{"status"}, {"diff"}, {"add", "work.txt"}, {"checkout", "--", "work.txt"}, {"worker-test"}, {"var", "GIT_EDITOR"}, {"var", "GIT_PAGER"}, {"fetch", "origin"}} {
		cmd := workspaceGit(append([]string{"-C", ws}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil && args[0] != "worker-test" && args[0] != "var" {
			t.Errorf("%v: %v %s", args, err, out)
		}
		if _, err := os.Stat(mark); !os.IsNotExist(err) {
			t.Fatalf("worker program ran during %v", args)
		}
	}
	if _, err := pushWorkspaceWithPersonHooks(root, ws, "saved"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Fatal("worker program ran on push")
	}
	if got := saveGit(t, remote, "rev-parse", "saved"); got != saveGit(t, ws, "rev-parse", "HEAD") {
		t.Fatal("wrong remote or commit")
	}
}
