package weave

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/shape/state"
)

func TestSaveRunWorkFailedPushKeepsPatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*testing.T, string, string)
		want string
	}{
		{"no origin", func(t *testing.T, root, ws string) { saveGit(t, root, "remote", "remove", "origin") }, "origin"},
		{"remote gone", func(t *testing.T, root, ws string) {
			saveGit(t, root, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
		}, "gone"},
		{"offline", func(t *testing.T, root, ws string) {
			saveGit(t, root, "remote", "set-url", "origin", "http://127.0.0.1:1/offline")
		}, "127.0.0.1"},
		{"remote moved", func(t *testing.T, root, ws string) {
			if err := os.WriteFile(filepath.Join(root, "remote.txt"), []byte("remote\n"), 0644); err != nil {
				t.Fatal(err)
			}
			saveGit(t, root, "add", "remote.txt")
			saveGit(t, root, "commit", "-qm", "remote moved")
			remote := strings.TrimSpace(saveGit(t, ws, "remote", "get-url", "origin"))
			saveGit(t, root, "push", remote, "HEAD:refs/heads/main")
		}, "rejected"},
		{"pre-push refused", func(t *testing.T, root, _ string) {
			hook := filepath.Join(root, ".git", "hooks", "pre-push")
			if err := os.WriteFile(hook, []byte("#!/bin/sh\necho refusal >&2\nexit 1\n"), 0755); err != nil {
				t.Fatal(err)
			}
		}, "pre-push hook refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, ws, run, store := saveRunFixture(t)
			tc.set(t, root, ws)
			where, err := saveRunWork(run)
			if err != nil || !strings.Contains(where, "patch ") || !strings.Contains(where, "push failed:") || !strings.Contains(where, tc.want) {
				t.Fatalf("save = %q, %v", where, err)
			}
			data, err := os.ReadFile(filepath.Join(store, "reaped", "demo-3.patch"))
			if err != nil || !strings.Contains(string(data), "worker commit") || !strings.Contains(string(data), "unstaged work") || !strings.Contains(string(data), "untracked work") {
				t.Fatalf("patch missing work: %v, %q", err, data)
			}
			if tc.name != "pre-push refused" && strings.Contains(where, "hook") {
				t.Fatalf("unrelated failure named a hook: %q", where)
			}
		})
	}
}

func TestSaveRunWorkPatchCannotBeWritten(t *testing.T) {
	root, _, run, store := saveRunFixture(t)
	saveGit(t, root, "remote", "remove", "origin")
	reaped := filepath.Join(store, "reaped")
	if err := os.Mkdir(reaped, 0755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(reaped, 0700) })
	if err := os.Chmod(reaped, 0500); err != nil {
		t.Fatal(err)
	}
	where, err := saveRunWork(run)
	if err == nil || where != "" || !strings.Contains(err.Error(), "patch not saved") || !strings.Contains(err.Error(), "push failed") {
		t.Fatalf("save = %q, %v", where, err)
	}
}

func TestStewardReapsAfterFailedPushPatch(t *testing.T) {
	root, _, run, store := saveRunFixture(t)
	saveGit(t, root, "remote", "remove", "origin")
	if err := state.SetAuto(os.Getenv("BASHY_HOME"), true); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	s := &weaveStory{ID: 7, Column: "doing", Lease: &weaveStoryLease{Holder: "manager", At: now.Add(-time.Hour)}, Runs: []sprintRun{run}, Thread: []weaveComment{{At: now.Add(-time.Hour), Author: stallAuthor, Kind: stallNudge, Body: "manager stalled"}}}
	if err := saveWeaveQueue(store, &weaveQueue{Stories: []*weaveStory{s}}); err != nil {
		t.Fatal(err)
	}
	stopped := false
	r, err := StewardStalls(context.Background(), StewardStallOptions{
		Now: now, Window: 30 * time.Minute,
		Seats: func(int64, string) (StallSeat, []StallSeat) {
			return StallSeat{Agent: "manager", LastOutput: now.Add(-2 * time.Hour)}, nil
		},
		InFlight:  func([]string) (string, bool) { return "", false },
		Tell:      func(string, string) error { return nil },
		Upward:    func(string) error { return nil },
		StopOwner: func(context.Context, *weaveStory) error { stopped = true; return nil },
		Reclaim:   func([]string) (int, error) { return 0, nil },
	})
	if err != nil || r.Reaped != 1 || !stopped {
		t.Fatalf("reap: %+v, %v, stopped=%v", r, err, stopped)
	}
	q, err := loadWeaveQueue(store)
	if err != nil || q.Stories[0].Column != "backlog" || !strings.Contains(q.Stories[0].Thread[len(q.Stories[0].Thread)-1].Body, "push failed") {
		t.Fatalf("reap card: %+v, %v", q, err)
	}
}

func saveRunFixture(t *testing.T) (root, ws string, run sprintRun, store string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	home, store := hermeticHome(t)
	root = filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	saveGit(t, root, "init", "-q", "-b", "main")
	saveGit(t, root, "config", "user.name", "Test")
	saveGit(t, root, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(root, "work.txt"), []byte("base\n"), 0644); err != nil {
		t.Fatal(err)
	}
	saveGit(t, root, "add", "work.txt")
	saveGit(t, root, "commit", "-qm", "base")
	base := strings.TrimSpace(saveGit(t, root, "rev-parse", "HEAD"))
	remote := filepath.Join(t.TempDir(), "remote.git")
	saveGit(t, root, "clone", "--bare", "-q", root, remote)
	ws = filepath.Join(t.TempDir(), "worker")
	saveGit(t, root, "clone", "-q", root, ws)
	saveGit(t, root, "remote", "add", "origin", remote)
	saveGit(t, ws, "remote", "set-url", "origin", remote)
	saveGit(t, ws, "config", "user.name", "Test")
	saveGit(t, ws, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(ws, "work.txt"), []byte("worker commit\n"), 0644); err != nil {
		t.Fatal(err)
	}
	saveGit(t, ws, "add", "work.txt")
	saveGit(t, ws, "commit", "-qm", "worker commit")
	if err := os.WriteFile(filepath.Join(ws, "work.txt"), []byte("unstaged work\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "new.txt"), []byte("untracked work\n"), 0644); err != nil {
		t.Fatal(err)
	}
	scratchQueue(t, home, "demo-save", root, &weaveItem{ID: 3, Workspace: ws, Branch: "main", BaseSHA: base})
	return root, ws, sprintRun{Repo: "demo", ID: 3, Queue: "demo-save"}, store
}

func saveGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	} else {
		return string(out)
	}
	return ""
}
