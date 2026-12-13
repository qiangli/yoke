// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package shape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/shape/selfbin"
)

// BashyDelegate is the production shaping agent: headless `bashy delegate`
// in genie mode, restricted to one allowed agent, in the candidate clone.
type BashyDelegate struct {
	// Bashy is the binary. Empty = "bashy" on PATH.
	Bashy string
	// Agent is the tool:model the delegation is pinned to, e.g. codex:<model>.
	Agent string
	// Timeout and IdleTimeout default to 20m and 15m (delegateTimeouts).
	Timeout     time.Duration
	IdleTimeout time.Duration
}

// delegateEnvAllow is everything the agent process inherits. The agent needs
// to find its own tooling and its own provider login; it never receives the
// console's environment wholesale, so no principal secret, session key or
// app data location can ride along.
var delegateEnvAllow = []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TMPDIR", "TERM", "BASHY_HOME", "BASHY_DELEGATE_DEPTH"}

// delegateEnvAllowWindows is what a Windows process needs on top of that to
// locate its profile, state and temp directories and to start at all — the
// Windows spelling of HOME/TMPDIR, plus the system root and executable
// lookup. None of these carries a secret.
var delegateEnvAllowWindows = []string{"USERPROFILE", "APPDATA", "LOCALAPPDATA", "TEMP", "TMP", "SystemRoot", "PATHEXT", "ComSpec"}

// delegateEnvNames is the allow-list for goos.
func delegateEnvNames(goos string) []string {
	if goos == "windows" {
		return append(append([]string(nil), delegateEnvAllow...), delegateEnvAllowWindows...)
	}
	return delegateEnvAllow
}

func delegateEnv(agent string) []string {
	var env []string
	for _, k := range delegateEnvNames(runtime.GOOS) {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env, "BASHY_DELEGATE_CALLER=genie", "BASHY_DELEGATE_ALLOW="+agent)
}

// delegateTimeouts fills the defaults. The idle watchdog counts agent output,
// and one model turn over a real app's tree (the ~340 KB launcher) can be
// silent for several minutes, so idle must outlast a single turn.
func (d BashyDelegate) delegateTimeouts() (timeout, idle time.Duration) {
	timeout, idle = d.Timeout, d.IdleTimeout
	if timeout == 0 {
		timeout = 20 * time.Minute
	}
	if idle == 0 {
		idle = 15 * time.Minute
	}
	return timeout, idle
}

// Delegate runs the agent and parses the bashy-chat-v1 envelope.
func (d BashyDelegate) Delegate(ctx context.Context, req DelegateRequest) (DelegateResult, error) {
	if req.Agent != "" {
		d.Agent = req.Agent
	}
	if strings.TrimSpace(d.Agent) == "" {
		return DelegateResult{}, errors.New("no shaping agent configured (tool:model)")
	}
	bin := selfbin.Resolve(d.Bashy)
	timeout, idle := d.delegateTimeouts()
	// cmd.Dir and --cwd both name the checkout. A relative Dir would be
	// resolved twice (by the OS for the child, again by the child for --cwd),
	// starting the agent outside the candidate's module.
	dir := req.Dir
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	cmd := exec.CommandContext(ctx, bin, "delegate", "--json", "--agent", d.Agent,
		"--timeout", timeout.String(), "--idle-timeout", idle.String(), "--cwd", dir, req.Task)
	cmd.Dir = dir
	cmd.Env = delegateEnv(d.Agent)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	runErr := cmd.Run()
	var env struct {
		SchemaVersion string `json:"schema_version"`
		Agent         string `json:"agent"`
		Identity      string `json:"identity"`
		Receipt       string `json:"receipt"`
		ExitCode      int    `json:"exit_code"`
		Output        string `json:"output"`
		Error         struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &env); err != nil {
		if runErr != nil {
			return DelegateResult{}, fmt.Errorf("delegate: %v: %s", runErr, strings.TrimSpace(stderr.String()))
		}
		return DelegateResult{}, fmt.Errorf("delegate: unreadable result envelope: %w", err)
	}
	// The envelope's agent field is the resolved executable path, which embeds
	// the operator's home directory. A candidate's agent is shown in the
	// console and written into commit trailers that can be pushed, so record
	// the configured tool:model instead.
	res := DelegateResult{Agent: d.Agent, Identity: env.Identity, Receipt: env.Receipt, Output: env.Output}
	if env.Error.Message != "" {
		return res, errors.New(env.Error.Message)
	}
	if runErr != nil || env.ExitCode != 0 {
		return res, fmt.Errorf("delegate: agent %s exited %d", res.Agent, env.ExitCode)
	}
	return res, nil
}
