package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/qiangli/yoke/pkg/capability"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/ladder"
	"github.com/qiangli/yoke/pkg/secrets"
)

// delegateDepthEnv bounds nested delegation (mirroring BASHY_MEET_DEPTH in
// pkg/meet). Every child spawned by `bashy delegate` receives depth+1; any
// nested call when depth >= 1 is refused before Invoke.
const delegateDepthEnv = "BASHY_DELEGATE_DEPTH"

func delegateDepth() int {
	n, _ := strconv.Atoi(strings.TrimSpace(os.Getenv(delegateDepthEnv)))
	return n
}

func guardDelegateDepth() error {
	if d := delegateDepth(); d >= 1 {
		return delegateFailure("denied", fmt.Sprintf("delegate: refusing nested delegation (%s=%d)", delegateDepthEnv, d))
	}
	return nil
}

// DelegateError is a machine-readable failure of a bounded delegation.
type DelegateError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *DelegateError) Error() string           { return e.Message }
func delegateFailure(kind, message string) error { return &DelegateError{kind, message} }

type delegateKey struct{}
type delegateGuard struct {
	allow       string
	genie       bool
	depth       int
	idle        time.Duration
	capRequired bool
	identity    string
	duration    time.Duration
}

// newDelegateGuard is the policy the environment sets, before any flag.
func newDelegateGuard() *delegateGuard {
	return &delegateGuard{allow: os.Getenv("BASHY_DELEGATE_ALLOW"), genie: os.Getenv("BASHY_DELEGATE_CALLER") == "genie", depth: delegateDepth()}
}

func delegation(ctx context.Context) *delegateGuard {
	g, _ := ctx.Value(delegateKey{}).(*delegateGuard)
	return g
}

func (g *delegateGuard) check(l Launch) error {
	model := l.ModelName
	if model == "" {
		model = l.Model
	}
	target := l.ToolName + ":" + model
	g.identity = target
	if model == "" {
		// A tool choosing its own model has no observed model binding.
		g.identity = l.ToolName
	}
	if g.genie {
		g.identity = capability.DelegateIdentity(l.ToolName, model)
	}
	allowed := strings.TrimSpace(g.allow) == "" && !g.genie
	for _, entry := range strings.Split(g.allow, ",") {
		entry = strings.TrimSpace(entry)
		if entry == target || (firstPartyTool(l.ToolName) && entry == firstPartyAlias(l.ToolName)+":"+model) {
			allowed = true
		}
	}
	if !allowed {
		return delegateFailure("denied", "delegate: target "+target+" is not allowed")
	}
	// CLI tool loops are opaque. An output-text estimate or a final usage event
	// cannot enforce a hard ceiling on intermediate calls. Refuse BEFORE launch.
	if g.capRequired {
		return delegateFailure("budget", "delegate: required dollar/token cap cannot be enforced by this vendor adapter")
	}
	// A first-party agent resolves its own model credential; the env scrub
	// still strips any metered vendor key from the child.
	if !firstPartyTool(l.ToolName) && (len(l.PreserveEnv) != 0 || len(l.CredentialEnvAliases) != 0) {
		return delegateFailure("denied", "delegate: metered credential bindings are not permitted")
	}
	return nil
}

// firstPartyTool reports whether the named tool is a first-party built-in
// compiled into bashy (fleet tool ycode, alias genie). It authenticates its
// model itself, so no vendor subscription login applies.
func firstPartyTool(name string) bool {
	t, ok := newCatalog().Tool(name)
	return ok && t.Builtin
}

func firstPartyAlias(name string) string {
	if name == "ycode" {
		return "genie"
	}
	return "ycode"
}

// Defense in depth AFTER launch environment overlays: no recipe may restore a
// metered credential or select a cloud billing backend. Vendor login state is
// queried through its CLI, never by opening a credential file in this process.
func scrubDelegateEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		k := strings.ToUpper(key)
		if strings.HasSuffix(k, "_API_KEY") || strings.HasSuffix(k, "_AUTH_TOKEN") ||
			strings.HasPrefix(k, "AWS_") || strings.HasPrefix(k, "AZURE_") ||
			strings.HasPrefix(k, "GOOGLE_") || strings.HasPrefix(k, "CLOUD_ML_") ||
			strings.HasPrefix(k, "CLAUDE_CODE_USE_") || k == "ANTHROPIC_BASE_URL" ||
			k == "OPENAI_BASE_URL" || k == "OPENAI_API_BASE" || k == "OPENAI_ORG_ID" {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ScrubDelegateEnv applies the subscription worker environment guard after
// launch overlays have been assembled.
func ScrubDelegateEnv(env []string) []string { return scrubDelegateEnv(env) }

// Auth checks use the same binary and scrubbed environment as the task. Their
// output is deliberately not returned: status errors can contain account data.
//
// The check itself is data, not code: each subscription worker declares its
// status spelling in the tool asset (cli.launch.auth), and this function only
// runs it. A tool that declares no check fails closed, exactly like an
// unknown adapter used to.
func delegateAuth(ctx context.Context, agent, cwd string, l Launch) error {
	if firstPartyTool(l.ToolName) {
		return nil
	}
	tool, ok := newCatalog().Tool(l.ToolName)
	if !ok || len(fleet.AuthCheckArgv(tool)) == 0 {
		return delegateFailure("auth", "delegate: no subscription login check for "+l.ToolName)
	}
	// The worker environment (per-worker config dir, vault subscription
	// token) resolves here so a missing credential fails with its own
	// cause instead of a generic "not logged in". agentCommand applies the
	// same environment to the probe below.
	if _, err := fleet.PrepareWorkerEnv(os.Environ(), nil, tool); err != nil {
		return delegateFailure("auth", "delegate: "+err.Error())
	}
	args := fleet.AuthCheckArgv(tool)
	probeCtx, cancel := context.WithTimeout(ctx, fleet.SubscriptionProbeTimeout)
	defer cancel()
	cmd := agentCommandWithNotice(probeCtx, agent, args, cwd, nil)
	setProcessGroup(cmd)
	cmd.Cancel = nil
	var out boundedAuthOutput
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second
	probeFailure := func(reason string) error {
		return delegateFailure("auth", fmt.Sprintf("delegate: %s subscription probe %s (no metered fallback)", l.ToolName, reason))
	}
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if probeCtx.Err() == context.DeadlineExceeded {
			return probeFailure("timed out")
		}
		return probeFailure("could not start")
	}
	err := waitForProcessTree(probeCtx, cmd, func() error { return killProcessTree(cmd) })
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if probeCtx.Err() == context.DeadlineExceeded {
			return probeFailure("timed out")
		}
		if code := cmd.ProcessState.ExitCode(); code != 0 {
			return probeFailure(fmt.Sprintf("failed (exit code %d)", code))
		}
		return probeFailure("failed while waiting for output")
	}
	if !fleet.CheckAuthOutput(tool, 0, string(out.data)) {
		return probeFailure("returned exit code 0 with no matching row")
	}
	return nil
}

// delegateWorkerEnv projects the subscription-worker environment onto a
// delegate child AFTER the scrubs: the per-worker config dir plus the vault
// OAuth token when the tool declares one. Resolution errors are swallowed
// here — delegateAuth already refused the launch with the specific cause, so
// the probe below only ever runs when resolution succeeds.
func delegateWorkerEnv(ctx context.Context, env []string) []string {
	if delegation(ctx) == nil {
		return env
	}
	l, ok := LaunchFrom(ctx)
	if !ok {
		return env
	}
	tool, ok := newCatalog().Tool(l.ToolName)
	if !ok {
		return env
	}
	prepared, err := fleet.PrepareWorkerEnv(os.Environ(), env, tool)
	if err != nil {
		return env
	}
	return prepared
}

// os/exec serializes writes when stdout and stderr share this writer.
type boundedAuthOutput struct{ data []byte }

func (b *boundedAuthOutput) Write(p []byte) (int, error) {
	n := len(p)
	if remaining := 16384 - len(b.data); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		b.data = append(b.data, p...)
	}
	return n, nil
}

type activityWriter struct {
	dst  io.Writer
	last *atomic.Int64
}

func (w activityWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.last.Store(time.Now().UnixNano())
	}
	return w.dst.Write(p)
}

// Match agentpty.IdleTimeout: either output stream counts as activity; input
// does not. Cancellation uses the existing runner's process-tree teardown.
func watchDelegateIdle(ctx context.Context, cmdOut, cmdErr io.Writer, idle time.Duration, started <-chan struct{}) (context.Context, io.Writer, io.Writer, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	stop := make(chan struct{})
	interval := idle / 4
	if interval <= 0 {
		interval = time.Nanosecond
	}
	go func() {
		select {
		case <-started:
			last.Store(time.Now().UnixNano())
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				if time.Since(time.Unix(0, last.Load())) >= idle {
					cancel(delegateFailure("idle", fmt.Sprintf("delegate: no output for %s", idle)))
					return
				}
			}
		}
	}()
	return ctx, activityWriter{cmdOut, &last}, activityWriter{cmdErr, &last}, func() { close(stop); cancel(nil) }
}

func finishDelegate(res Result, err error, g *delegateGuard) (delegateResult, error) {
	// Only a started task has a measured duration.
	if g.duration > 0 {
		outcome := 0.0
		if err == nil && res.ExitCode == 0 {
			outcome = 1
		}
		recordErr := capability.RecordDelegation(ladder.Event{
			Agent: g.identity, DelegateWallMS: max(1, g.duration.Milliseconds()),
			Outcome: outcome, Duty: ladder.DutyCode, Points: ladder.Points(1),
		}, os.Getenv("BASHY_LADDER_STORE"))
		err = errors.Join(err, recordErr)
	}

	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("delegate: vendor exited %d", res.ExitCode)
	}
	result := delegateResult{Result: res, Receipt: os.Getenv("BASHY_ATTEST_ID"), Identity: g.identity, Exit: res.ExitCode}
	if err != nil {
		var failure *DelegateError
		if !errors.As(err, &failure) {
			kind := "vendor"
			if errors.Is(err, context.DeadlineExceeded) {
				kind = "timeout"
			}
			failure = &DelegateError{kind, err.Error()}
		}
		result.Error = failure
		if result.Exit == 0 {
			result.Exit = 1
		}
		result.ExitCode = result.Exit
	}
	return result, err
}

type delegateResult struct {
	Result
	Receipt  string         `json:"receipt"`
	Identity string         `json:"identity"`
	Exit     int            `json:"exit"`
	Error    *DelegateError `json:"error,omitempty"`
}

// delegateLaneArgs pins the login lane for the task as well as the probe,
// from the tool asset (cli.launch.auth.lane_args). Scrubbing the process
// environment alone is insufficient when a vendor loads a provider or key
// helper from its settings. These are documented vendor CLI/config switches,
// now declared per tool instead of switched on the tool name.
func delegateLaneArgs(toolName string) []string {
	if tool, ok := newCatalog().Tool(toolName); ok {
		return tool.CLI.Launch.Auth.LaneArgs
	}
	return nil
}

// DelegateSubscriptionArgs pins supported workers to their subscription login.
func DelegateSubscriptionArgs(tool string) []string { return delegateLaneArgs(tool) }

// DelegateWorkerEnv is the gateway's form of delegateWorkerEnv: scrub, then
// project the per-worker config dir and the vault OAuth token declared by
// the tool asset. An unknown tool or a failed projection keeps the scrubbed
// environment, so the worker reports missing rather than borrowing a key.
func DelegateWorkerEnv(toolName string, env []string) []string {
	scrubbed := scrubDelegateEnv(secrets.WorkerEnv("", env, nil, nil, nil, os.Stderr))
	tool, ok := newCatalog().Tool(toolName)
	if !ok {
		return scrubbed
	}
	prepared, err := fleet.PrepareWorkerEnv(os.Environ(), scrubbed, tool)
	if err != nil {
		return scrubbed
	}
	return prepared
}

func delegateBudgetFailure(err error) error {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return delegateFailure("budget", err.Error())
}
