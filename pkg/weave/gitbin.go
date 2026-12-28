package weave

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/qiangli/yoke/external/gitscm"
)

// gitBin is the git executable weave execs — the one bashy provisions (MinGit
// on Windows) or the platform git, never an assumption about PATH. A seam so
// tests can point it at a fake. See gitscm.Path for the bug this closes.
var gitBin = gitscm.Path

// gitFor is the single hook policy for Git calls made by weave. Only a
// worker-owned clone or worktree may suppress hooks; the person's checkout and
// remote operations retain Git's normal hook behavior.
func gitFor(ctx context.Context, workerWorkspace bool, args ...string) *exec.Cmd {
	if workerWorkspace {
		args = append([]string{"-c", "core.hooksPath=" + os.DevNull}, args...)
	}
	return exec.CommandContext(ctx, gitBin(), args...)
}

func workspaceGit(args ...string) *exec.Cmd { return gitFor(context.Background(), true, args...) }
func personGit(args ...string) *exec.Cmd    { return gitFor(context.Background(), false, args...) }
func workspaceGitContext(ctx context.Context, args ...string) *exec.Cmd {
	return gitFor(ctx, true, args...)
}
func personGitContext(ctx context.Context, args ...string) *exec.Cmd {
	return gitFor(ctx, false, args...)
}

// A local clone does not copy .git/hooks. Resolve the person's effective hook
// directory before pushing from the worker clone, including core.hooksPath.
func personHooksPath(root string) (string, error) {
	if root == "" {
		return "", fmt.Errorf("original repository is unknown")
	}
	get := func(args ...string) (string, error) {
		out, err := personGit(append([]string{"-C", root}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	path, err := get("config", "--get", "core.hooksPath")
	if err != nil {
		path, err = get("rev-parse", "--git-path", "hooks")
	}
	if err != nil {
		return "", fmt.Errorf("resolve original repository settings: %w", err)
	}
	if path == "" {
		path = root
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.Clean(path), nil
}

func pushWorkspaceWithPersonHooks(root, workspace, branch string) (string, error) {
	hooks, err := personHooksPath(root)
	if err != nil {
		return "", err
	}
	cmd := personGit("-C", workspace, "-c", "core.hooksPath="+hooks,
		"push", "origin", "HEAD:refs/heads/"+branch)
	trace, traceErr := os.CreateTemp("", "weave-push-trace-*")
	if traceErr == nil {
		trace.Close()
		defer os.Remove(trace.Name())
		cmd.Env = append(os.Environ(), "GIT_TRACE2_EVENT="+trace.Name())
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if traceErr == nil && refusedPrePushHook(trace.Name()) {
			return "", fmt.Errorf("pre-push hook refused: push: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return "", fmt.Errorf("push: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Git's trace records the hook child exit independently of push transport
// errors, so only an actual hook refusal is labeled as one.
func refusedPrePushHook(path string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var hookChildren = map[int]bool{}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var event struct {
			Event      string   `json:"event"`
			ChildClass string   `json:"child_class"`
			ChildID    int      `json:"child_id"`
			Argv       []string `json:"argv"`
			Code       int      `json:"code"`
		}
		if json.Unmarshal(line, &event) != nil {
			continue
		}
		if event.Event == "child_start" && event.ChildClass == "hook" && len(event.Argv) > 0 && filepath.Base(event.Argv[0]) == "pre-push" {
			hookChildren[event.ChildID] = true
		}
		if event.Event == "child_exit" && hookChildren[event.ChildID] && event.Code != 0 {
			return true
		}
	}
	return false
}
