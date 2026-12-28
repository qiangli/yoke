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

// gitFor is the single hook policy for Git calls made by weave. Bashy-managed
// workspace maintenance suppresses hooks. The person's checkout and
// delivery pushes retain Git's normal hook behavior.
func gitFor(ctx context.Context, suppressHooks bool, args ...string) *exec.Cmd {
	if suppressHooks {
		opts, err := workerOptions(ctx, args)
		if err != nil {
			cmd := exec.CommandContext(ctx, gitBin())
			cmd.Err = fmt.Errorf("inspect worker Git configuration: %w", err)
			return cmd
		}
		for len(args) >= 2 && (args[0] == "-C" || args[0] == "-c") {
			opts = append(opts, args[:2]...)
			args = args[2:]
		}
		if len(args) > 0 {
			verb := args[0]
			opts = append(opts, verb)
			args = args[1:]
			switch verb {
			case "diff", "format-patch":
				opts = append(opts, "--no-ext-diff", "--no-textconv", "--no-color", "--src-prefix=a/", "--dst-prefix=b/")
			// Git takes the first configured remote.*pack value. A later
			// -c setting cannot override it, but a command option can.
			case "fetch", "pull", "ls-remote":
				opts = append(opts, "--upload-pack=git-upload-pack")
			case "push":
				opts = append(opts, "--receive-pack=git-receive-pack")
			}
		}
		args = append(opts, args...)
	}
	return exec.CommandContext(ctx, gitBin(), args...)
}

// Git has no wildcard -c option. Enumerate named drivers and aliases without
// reading their values into argv. Do this before invoking any worktree command.
func workerOptions(ctx context.Context, args []string) ([]string, error) {
	opts := []string{"--no-pager", "--no-optional-locks"}
	set := func(key, value string) { opts = append(opts, "-c", key+"="+value) }
	for _, kv := range []string{
		"core.hooksPath=" + os.DevNull,
		"core.fsmonitor=false",
		"core.sshCommand=ssh",
		"core.editor=false",
		"core.pager=cat",
		"core.askPass=false",
		"credential.helper=",
		"credential.interactive=false",
		"commit.gpgSign=false",
		"tag.gpgSign=false",
		"gpg.program=gpg",
		"gpg.openpgp.program=gpg",
		"gpg.x509.program=gpgsm",
		"gpg.ssh.program=ssh-keygen",
		"protocol.ext.allow=never",
		"submodule.recurse=false",
		"core.alternateRefsCommand=false",
		"protocol.allow=never",
		"protocol.file.allow=user",
		"protocol.https.allow=always",
		"protocol.http.allow=always",
		"protocol.ssh.allow=always",
		"protocol.git.allow=always",
	} {
		opts = append(opts, "-c", kv)
	}
	if len(args) >= 2 && args[0] == "-C" {
		query := append(append([]string{}, opts...), "-C", args[1], "config", "--includes", "--name-only", "--null", "--list")
		names, err := exec.CommandContext(ctx, gitBin(), query...).Output()
		if err != nil {
			return nil, err
		}
		for _, key := range strings.Split(string(names), "\x00") {
			section, _, _ := strings.Cut(key, ".")
			field := key[strings.LastIndexByte(key, '.')+1:]
			switch section {
			case "alias":
				set(key, "")
			case "filter":
				switch field {
				case "clean", "smudge", "process":
					set(key, "")
				case "required":
					set(key, "false")
				}
			case "credential":
				if field == "helper" {
					set(key, "")
				}
			case "diff":
				if field == "textconv" || field == "command" || field == "external" {
					set(key, "false")
				}
			case "merge":
				if field == "driver" {
					set(key, "false")
				}
			}
		}
	}
	return opts, nil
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
	// Use the person's Git directory for remote selection, credentials and
	// transport. Only the tree and objects come from the worker.
	gitDir, err := personGit("-C", root, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		return "", err
	}
	head, err := workspaceGit("-C", workspace, "rev-parse", "--verify", "HEAD^{commit}").Output()
	if err != nil {
		return "", err
	}
	objects, err := workspaceGit("-C", workspace, "rev-parse", "--path-format=absolute", "--git-path", "objects").Output()
	if err != nil {
		return "", err
	}
	cmd := personGit("-C", root, "--git-dir="+strings.TrimSpace(string(gitDir)), "--work-tree="+workspace, "-c", "core.hooksPath="+hooks, "push", "origin", strings.TrimSpace(string(head))+":refs/heads/"+branch)
	cmd.Env = append(os.Environ(), "GIT_ALTERNATE_OBJECT_DIRECTORIES="+strings.TrimSpace(string(objects)))
	trace, traceErr := os.CreateTemp("", "weave-push-trace-*")
	if traceErr == nil {
		trace.Close()
		defer os.Remove(trace.Name())
		cmd.Env = append(cmd.Env, "GIT_TRACE2_EVENT="+trace.Name())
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
