//go:build !windows

package weave

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/agentlaunch"
	"github.com/qiangli/yoke/pkg/room"
)

func TestControlSessionScopesWeaveRun(t *testing.T) {
	isolateResourceLifecycle(t)
	t.Setenv("WEAVE_CONDUCTOR", "owner")
	root := t.TempDir()
	dir, err := ensureWeaveQueueDir(root)
	if err != nil {
		t.Fatal(err)
	}
	q := &weaveQueue{Root: root}
	ids := []string{}
	for i := int64(1); i <= 2; i++ {
		child := exec.CommandContext(t.Context(), "sleep", "30")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		go child.Wait()
		pid := child.Process.Pid
		it := &weaveItem{ID: i, Workspace: filepath.Join(dir, "workspaces", fmt.Sprintf("issue-%d", i)), Owner: "owner", State: "working", WrapperPid: pid, WrapperStartID: "birth"}
		q.Items = append(q.Items, it)
		id := fmt.Sprintf("weave-%d-%d", i, pid)
		if err := room.Join(room.Card{ID: id, PID: pid, Mode: "weave", Cwd: it.Workspace}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := saveWeaveQueue(dir, q); err != nil {
		t.Fatal(err)
	}
	if err := saveWeaveAutopilotLease(dir, weaveOrchestratorLease{Holder: "owner", Generation: 3}); err != nil {
		t.Fatal(err)
	}
	lookup := func(context.Context, int) (string, error) { return "birth", nil }
	if err := ControlSession(t.Context(), ids[0], "kill", func(context.Context, int) (string, error) { return "reused", nil }); err == nil {
		t.Fatal("controlled stale wrapper")
	}
	if err := ControlSession(t.Context(), ids[0], "pause", lookup); err != nil {
		t.Fatal(err)
	}
	room.Leave(ids[0])
	if err := ControlSession(t.Context(), ids[0], "resume", lookup); err == nil || !strings.Contains(err.Error(), "missing launch_spec") {
		t.Fatalf("expected same paused run after room exit: %v", err)
	}
	got, err := loadWeaveQueue(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Items[0].State != "paused" || got.Items[1].State != "working" || got.Items[1].PauseRequestedBy != "" {
		t.Fatalf("states %s %s", got.Items[0].State, got.Items[1].State)
	}
	if l, ok, err := loadWeaveAutopilotLease(dir); err != nil || !ok || l.Generation != 3 {
		t.Fatalf("lease: %+v %v", l, err)
	}
	if err := ControlSession(t.Context(), ids[1], "kill", lookup); err != nil {
		t.Fatal(err)
	}
	got, err = loadWeaveQueue(dir)
	if err != nil || got.Items[0].State != "paused" || got.Items[1].State != "killed" {
		t.Fatalf("kill: %+v %v", got, err)
	}
}

func TestControlSessionRejectsInvalidRun(t *testing.T) {
	isolateResourceLifecycle(t)
	for _, verb := range []string{"pause", "resume"} {
		for _, v := range []string{"0", "-1"} {
			if out, code := runWeave(t, verb, "--run", v); code == 0 || !strings.Contains(out, "positive") {
				t.Errorf("%s --run %s exit %d: %s", verb, v, code, out)
			}
		}
	}
}

// Exercise the actual detached launcher when the candidate binary is provided.
// The unit-test executable itself cannot serve "weave start --resume".
func TestControlSessionLiveResume(t *testing.T) {
	bin := os.Getenv("BASHY_BIN")
	if bin == "" {
		t.Skip("set BASHY_BIN to the bashy candidate")
	}
	cache, adapters := os.Getenv("BASHY_ADAPTER_CACHE"), os.Getenv("BASHY_ADAPTERS_ROOT")
	isolateResourceLifecycle(t)
	t.Setenv("BASHY_ADAPTER_CACHE", cache)
	t.Setenv("BASHY_ADAPTERS_ROOT", adapters)
	t.Setenv("GOPROXY", "off")
	old := agentlaunch.SetupShell
	agentlaunch.SetupShell = func() (string, error) { return bin, nil }
	t.Cleanup(func() { agentlaunch.SetupShell = old })
	root := t.TempDir()
	initMemoryTestRepo(t, root)
	root, err := weaveRepoRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := ensureWeaveQueueDir(root)
	if err != nil {
		t.Fatal(err)
	}
	const id = "weave-1-12345"
	workspace := filepath.Join(dir, "workspaces", "issue-1")
	gitE2E(t, root, "clone", "-q", root, workspace)
	gitE2E(t, workspace, "checkout", "-qb", "agent/weave-issue-1")
	t.Setenv("WEAVE_CONDUCTOR", "fixture")
	it := &weaveItem{ID: 1, State: "paused", Owner: "fixture", Title: "fixture", Workspace: workspace, Branch: "agent/weave-issue-1", PausedSession: id, LaunchSpec: &weaveLaunchSpec{Tool: "/bin/sleep", Argv: []string{"3"}, PTY: "never"}}
	if err := saveWeaveQueue(dir, &weaveQueue{Root: root, Items: []*weaveItem{it}}); err != nil {
		t.Fatal(err)
	}
	if err := ControlSession(t.Context(), id, "resume", nil); err != nil {
		out, _ := os.ReadFile(filepath.Join(dir, "logs", "issue-1-wrapper.log"))
		t.Fatalf("resume: %v: %s", err, out)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		q, err := loadWeaveQueue(dir)
		if err != nil {
			t.Fatal(err)
		}
		it = q.Items[0]
		if it.State == "no-op" && it.ResourceTerminated {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("resumed wrapper state %q terminated %t", it.State, it.ResourceTerminated)
}
