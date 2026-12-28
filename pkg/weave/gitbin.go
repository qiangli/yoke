package weave

import (
	"context"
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
		return "", fmt.Errorf("resolve original repository hooks: %w", err)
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
	out, err := personGit("-C", workspace, "-c", "core.hooksPath="+hooks,
		"push", "origin", "HEAD:refs/heads/"+branch).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("push: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}
