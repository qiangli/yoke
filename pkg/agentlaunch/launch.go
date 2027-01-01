package agentlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/agentpty"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/secrets"
)

// Options controls launch rendering for callers that need to layer local
// policy such as read-only review or a codex sandbox override.
type Options struct {
	// AllowRetired explicitly permits historical bindings for new launches.
	AllowRetired bool
	Sandbox      string
	ReadOnly     bool
	// Shaping selects Claude's edit approval mode for a candidate checkout.
	Shaping bool
	// WritableRoots adds explicitly granted paths only to workspace-write Codex launches.
	WritableRoots []string
	// Workspace is the orchestrator-allocated project directory. Tools opt in to
	// receiving it through their fleet launch metadata; an empty value leaves
	// historical argv unchanged. Callers may pass fleet.WorkspaceToken when the
	// concrete path will only be known immediately before exec.
	Workspace string
	// Attended strips the auto-approve kill-switches (leaving the tool's own
	// approval gate ON and its write capability intact) for a session a human is
	// driving. Unlike ReadOnly it does NOT pin the sandbox read-only. See
	// StripKillSwitches. Overridden by AllowUnsafe.
	Attended bool
	// AllowUnsafe is the operator's explicit acceptance of unattended full access
	// (the --yolo flag): keep the approval-gate kill-switches AND skip the
	// uncontained-host guard, for a session supervised remotely via steer rather
	// than at the agent's terminal.
	AllowUnsafe bool
	// DenyUnsafe is the operator's explicit refusal on the command line
	// (--no-yolo). Override precedence, most specific wins (operator rule
	// 2026-11-20): system defaults (containment, a tool's default) < shell
	// env/config < the command's env/config ($BASHY_ALLOW_UNSAFE_AGENT_LAUNCH)
	// < the command-line flag. So DenyUnsafe beats containment, the env and a
	// tool default: the kill-switches are stripped and the approval gate stays
	// ON. --yolo and --no-yolo together are a usage error at the CLI.
	DenyUnsafe bool
	DryRun     bool

	// Steer resolves the tool's INTERACTIVE launch (steer_exec) instead of its
	// headless one-shot, because a one-shot has nothing to interrupt: it runs the
	// prompt and exits before any steer could arrive.
	//
	// Fails loudly when the tool has no steerable launch. A caller that asked to
	// be able to interrupt an agent must not be silently handed one it cannot.
	Steer bool

	// Fork resolves the tool's context-inheriting FORK launch (fork_exec) instead
	// of the fresh headless one-shot: the spawned session inherits the caller's live
	// transcript (this is `delegate self`). Session is the current session id the
	// fork template substitutes for {session}. Fails loudly when the tool declares
	// no fork_exec — the caller (delegate) checks CanFork first and falls back to a
	// fresh instance, so reaching this error means a fork was forced on a tool that
	// cannot do one.
	Fork    bool
	Session string

	// ACP resolves the tool's ACP launch (acp_exec) instead of its headless or
	// steerable one — the transport in pkg/chat/acp.go, rungs 1 and 2.
	//
	// It is a launch KIND like Steer and Fork, and for the same reason: the ACP
	// argv is its own template with its own {model} slot, and a tool may declare
	// it and NOTHING else. Resolving such a tool through the headless template
	// asks a question it has no answer to, and the launcher refuses a perfectly
	// drivable binding on the strength of a template it will never run.
	//
	// Fails loudly when the tool declares no acp_exec. chat's ACP branch treats
	// that failure as "not mine" and falls through to the rung below, so a tool
	// that never declared ACP is untouched.
	ACP bool

	// Containerized, when non-nil, is this request's containment probe, used in
	// place of the package-level Containerized. It lets a host (pkg/chat) supply
	// its own probe per invocation instead of swapping the global, which races
	// when invocations run concurrently. It only ever WIDENS what the env opt-in
	// and AllowUnsafe already decide; ReadOnly still strips regardless.
	Containerized func() bool

	// Unsafe is the resolved tool's declared kill-switch spelling (catalog
	// cli.launch.unsafe). Zero means "not declared": the core tables apply.
	Unsafe fleet.ToolUnsafe

	// DisableConnectors applies the tool's own account-connector off switch
	// (codex --disable apps; claude ENABLE_CLAUDEAI_MCP_SERVERS=false) for an
	// unattended one-shot launched by an agent.
	DisableConnectors bool
}

// ConnectorOffSpec names the CLI flags and environment variables that keep a
// tool's person/account connectors off during an unattended one-shot.
type ConnectorOffSpec struct {
	Args []string
	Env  []string
	// OnEnv undoes an off switch inherited from a starter that was itself
	// started with its connectors off.
	OnEnv []string
}

// connectorOffSpecs is the single table of per-tool account-connector switches.
// Tools with no account-hosted connectors (agy, opencode, muse) have no entry.
var connectorOffSpecs = map[string]ConnectorOffSpec{
	"codex":  {Args: []string{"--disable", "apps"}},
	"claude": {Env: []string{"ENABLE_CLAUDEAI_MCP_SERVERS=false"}, OnEnv: []string{"ENABLE_CLAUDEAI_MCP_SERVERS=true"}},
}

// ConnectorOff returns the tool's account-connector off switch, if it has one.
func ConnectorOff(tool string) (ConnectorOffSpec, bool) {
	spec, ok := connectorOffSpecs[tool]
	return spec, ok
}

// ApplyConnectorOffArgs inserts the tool's connector-off flags into args
// without duplicating them.
func ApplyConnectorOffArgs(tool string, args []string) []string {
	spec, ok := connectorOffSpecs[tool]
	if !ok || len(spec.Args) == 0 {
		return args
	}
	if tool == "codex" && (ContainsArgSequence(args, []string{"--disable", "apps"}) || containsArg(args, "--disable=apps")) {
		return args
	}
	out := slices.Clone(args)
	if len(out) > 0 && out[0] == "exec" {
		return slices.Insert(out, 1, spec.Args...)
	}
	if i := slices.Index(out, "--"); i >= 0 {
		return slices.Insert(out, i, spec.Args...)
	}
	return append(slices.Clone(spec.Args), out...)
}

// ApplyConnectorOffEnv sets the tool's connector-off environment variables in
// env, replacing any inherited entry for the same variable name.
func ApplyConnectorOffEnv(tool string, env []string) []string {
	return replaceEnv(env, connectorOffSpecs[tool].Env)
}

// ApplyConnectorOnEnv keeps the tool's account connectors on for a launch that
// asked for them, whatever the starter's own environment says.
func ApplyConnectorOnEnv(tool string, env []string) []string {
	return replaceEnv(env, connectorOffSpecs[tool].OnEnv)
}

func replaceEnv(env, set []string) []string {
	if len(set) == 0 {
		return env
	}
	out := slices.Clone(env)
	for _, kv := range set {
		key, _, ok := strings.Cut(kv, "=")
		if !ok || key == "" {
			continue
		}
		out = slices.DeleteFunc(out, func(pair string) bool {
			return strings.HasPrefix(pair, key+"=")
		})
		out = append(out, kv)
	}
	return out
}

// ApplyConnectorOff applies both the CLI flags and environment variables that
// keep account connectors off for l's tool.
func ApplyConnectorOff(l *Launch) {
	if l == nil {
		return
	}
	l.Args = ApplyConnectorOffArgs(l.ToolName, l.Args)
	l.Env = ApplyConnectorOffEnv(l.ToolName, l.Env)
}

// containerized returns the request's containment probe result, falling back
// to the package-level Containerized.
func (opt Options) containerized() bool {
	if opt.Containerized != nil {
		return opt.Containerized()
	}
	return Containerized()
}

// Launch is a fully resolved agent invocation. Args excludes the prompt.
type Launch struct {
	Nick string
	Tool string
	// SetupWrapped is the tool's own executable when Tool is the setup shell
	// that runs the tool's declared setup before exec'ing it; empty otherwise.
	SetupWrapped string
	ToolName     string
	Model        string
	ModelName    string
	Args         []string
	// WorkspacePreflight is a fully resolved, read-only command (including its
	// reporting prompt) whose {workspace} token is bound immediately before exec.
	// Empty means the tool does not declare a workspace preflight.
	WorkspacePreflight []string
	// PreserveEnv contains environment-variable names whose launcher-owned
	// credential entries must survive the child credential firewall. Values are
	// never stored in a Launch.
	PreserveEnv         []string
	NativeCredentialEnv []string
	// CredentialEnvAliases projects a credential found under one of the source
	// names onto the CLI-specific target name. It carries names only: the child
	// firewall copies the opaque value after it has scrubbed the environment.
	CredentialEnvAliases map[string][]string

	// TakesPrompt reports whether the prompt goes on the command line. A steerable
	// launch may open an EMPTY session (codex, opencode) and expect the first
	// message to arrive over the control channel instead.
	TakesPrompt bool

	// Effort is the named agent's declared reasoning effort (fleet
	// Agent.Effort); empty when undeclared or when the launch is not a named
	// agent. The launch argv does NOT carry it: the consumer that knows the
	// tool's flag applies it (cligw's worker), and refuses a tool without one.
	Effort string

	// ManagedTool is the registry's pinned, binmgr-managed install for this
	// tool (cli.managed): nil when the launch runs a PATH name or an explicit
	// override. When set, Tool is already the pin's cache path, and
	// EnsureManaged downloads + verifies it on first use. See fleet/managed.go.
	ManagedTool *binmgr.Tool
	// Env is KEY=VALUE pairs the registry asks every launch of this tool to
	// set — a managed install's self-update switch. Applied by ApplyLaunchEnv
	// at each consumer's child-environment build.
	Env []string
	// FailEvents is the recipe's events_fail matcher: an event kind that means
	// the turn failed even when the tool exited 0.
	FailEvents fleet.EventsDone

	// overridden marks a managed tool launched through an explicit operator
	// override (see resolveManaged), so later rendering keeps that path.
	overridden bool
}

// WorkerCredentialNames returns the model and native sign-in contracts.
// Delegate uses its separate subscription admission and projection path.
func (l Launch) WorkerCredentialNames() []string {
	return append(slices.Clone(l.PreserveEnv), l.NativeCredentialEnv...)
}

func (l Launch) Binding() string {
	if l.ModelName == "" {
		return ""
	}
	return l.ToolName + ":" + l.ModelName
}

func (l Launch) Named() bool {
	return l.Nick != "" && l.Nick != l.ToolName && !strings.Contains(l.Nick, ":")
}

func (l Launch) Argv(prompt string) []string {
	out := make([]string, 0, len(l.Args)+2)
	out = append(out, l.Tool)
	out = append(out, l.Args...)
	return append(out, prompt)
}

// RenderWorkspace replaces the generic workspace placeholder in argv. It is
// intentionally tool-agnostic: the fleet profile, not weave, chooses which CLI
// flag carries the path.
func RenderWorkspace(argv []string, workspace string) ([]string, error) {
	return RenderWorkspaceGOCache(argv, workspace, "")
}

// RenderWorkspaceGOCache is RenderWorkspace plus the sandbox grant for the
// orchestrator-managed build cache; an empty gocache drops the grant.
func RenderWorkspaceGOCache(argv []string, workspace, gocache string) ([]string, error) {
	if strings.TrimSpace(workspace) == "" {
		return nil, errors.New("agent launch: allocated workspace is empty")
	}
	out := append([]string(nil), argv...)
	for i, arg := range out {
		out[i] = fleet.BindGOCache(strings.ReplaceAll(arg, fleet.WorkspaceToken, workspace), gocache)
	}
	for _, arg := range out {
		if strings.Contains(arg, fleet.WorkspaceToken) {
			return nil, fmt.Errorf("agent launch: unresolved %s in argv", fleet.WorkspaceToken)
		}
	}
	return out, nil
}

const workspacePreflightPrompt = "Report the absolute current working directory or project directory. Do not modify files. Print exactly PWD=<absolute-path> and nothing else."

type LaunchProfile struct {
	Args            []string
	UnsafeArgs      []string
	UnsafeArgsAfter bool
}

var SeededProfiles = map[string]LaunchProfile{
	// -p is print mode, and it is stated rather than inferred. Without it claude
	// decides it is headless by looking at whether stdout is a terminal — true on
	// a pipe, FALSE the moment the agent is given a PTY (to clear a trust prompt,
	// or to be steered mid-run), at which point it opens its REPL and waits
	// forever. Every other tool here already declares its headless mode; claude
	// was the only one relying on the guess.
	"claude":   {Args: []string{"-p"}, UnsafeArgs: []string{"--dangerously-skip-permissions"}},
	"codex":    {Args: []string{"exec", "--skip-git-repo-check", "--sandbox", "workspace-write"}},
	"agy":      {Args: []string{"--print-timeout", "40m", "-p"}, UnsafeArgs: []string{"--dangerously-skip-permissions"}},
	"opencode": {Args: []string{"run"}, UnsafeArgs: []string{"--auto"}, UnsafeArgsAfter: true},
}

var NewCatalog = func() *fleet.Catalog { return fleet.New() }

// SetupShell is the shell that runs a tool's declared setup before the tool:
// bashy itself (the launcher), so the snippet sees the same userland on every
// OS. A variable so tests never exec the test binary.
var SetupShell = os.Executable

// ToolStateDir is the bashy-owned config directory private to one tool:model
// binding ($BASHY_HOME/tool-state/<tool>/<model>, ~/.bashy when BASHY_HOME is
// unset), created 0700 unless dryRun. A setup writes the CLI's provider config
// here and points the CLI at it through its own config-location variable, so
// the user's own configuration of that CLI is never rewritten.
func ToolStateDir(tool, model string, dryRun bool) (string, error) {
	root := strings.TrimSpace(os.Getenv("BASHY_HOME"))
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("agent launch: tool state dir: %w", err)
		}
		root = filepath.Join(home, ".bashy")
	}
	if model == "" {
		model = "_"
	}
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r == '/' || r == '\\' || r == ':' || r == os.PathSeparator {
				return '_'
			}
			return r
		}, s)
	}
	dir := filepath.Join(root, "tool-state", clean(tool), clean(model))
	if !dryRun {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", fmt.Errorf("agent launch: tool state dir: %w", err)
		}
	}
	return dir, nil
}

// applySetup wraps a resolved launch whose tool declares cli.launch.setup:
// the launch becomes `bashy --bashsharp -c '<setup>; exec "$@"' <tool> <args...>`
// (Bash#, a superset of the classic shell, so a setup is written in bashy's own
// language), so the
// snippet runs in the tool's own child environment and working directory and
// then the tool replaces it. Every consumer (delegate, chat, weave, cligw)
// runs a Launch as Tool+Args(+prompt), so all of them get the setup without
// knowing it exists; a trailing prompt stays the last "$@" argument.
func applySetup(l *Launch, tool fleet.Tool, vars fleet.LaunchVars) error {
	script := tool.SetupScript(vars)
	if script == "" {
		return nil
	}
	shell, err := SetupShell()
	if err != nil || shell == "" {
		return fmt.Errorf("agent launch: tool %q declares a setup, but bashy cannot locate itself to run it: %v", tool.Name, err)
	}
	args := []string{"--bashsharp", "-c", script + "\nexec \"$@\"", tool.Name + "-setup", l.Tool}
	l.Args = append(args, l.Args...)
	l.SetupWrapped = l.Tool
	l.Tool = shell
	return nil
}

// ExecBinary resolves the tool's own binary for a per-command exec override
// (a print command with its own `exec:`, e.g. `openclaw message send
// --json ...`).
//
// Such a command is the tool's own subcommand, not an agent turn: the caller
// runs this binary directly with the rendered exec argv — no setup wrapper
// (applySetup) and no launch-declared env/state_dir redirect (cli.launch.env)
// — so the subcommand sees the user's own tool config. Managed-binary
// resolution still applies: a managed tool resolves to its pinned cache path
// (or an explicit override) and carries the managed install's env; an
// explicit override wins out loud, as in resolveManaged. An unknown tool
// resolves to its own name, leaving the PATH lookup downstream.
func ExecBinary(toolName string, newCatalog CatalogFunc) (bin string, env []string, managed *binmgr.Tool, err error) {
	if newCatalog == nil {
		newCatalog = NewCatalog
	}
	tool, known := newCatalog().Tool(toolName)
	if !known {
		return toolName, nil, nil, nil
	}
	if p, ok := tool.ManagedOverride(os.Getenv); ok {
		return p, nil, nil, nil
	}
	if tool.IsManaged() {
		bt, err := fleet.BinmgrTool(tool)
		if err != nil {
			return "", nil, nil, err
		}
		path, err := binmgr.InstallPath(bt)
		if err != nil {
			return "", nil, nil, fmt.Errorf("agent launch: tool %q managed install %s: %w (set %s to launch another binary explicitly)",
				tool.Name, bt.Version, err, fleet.ToolBinaryOverrideEnv(tool.Name))
		}
		env, err = managedEnv(tool)
		return path, env, &bt, err
	}
	return tool.Binary(), nil, nil, nil
}

type CatalogFunc func() *fleet.Catalog

func Resolve(name string, opt Options) (Launch, error) {
	return ResolveWithCatalog(name, opt, NewCatalog)
}

func ResolveWithCatalog(name string, opt Options, newCatalog CatalogFunc) (Launch, error) {
	if newCatalog == nil {
		newCatalog = NewCatalog
	}
	lnch := Launch{Nick: name, Tool: name, ToolName: name}
	cat := newCatalog()

	var toolName, modelName string
	namedAgent := false
	if a, ok := cat.Agent(name); ok {
		if !opt.AllowRetired {
			if err := a.CheckRetired(fleet.KindAgent, a.Name); err != nil {
				return lnch, err
			}
		}
		toolName, modelName, lnch.Nick = a.Tool, a.Model, a.Name
		lnch.Effort = a.Effort
		namedAgent = true
	} else if t, m, ok := strings.Cut(name, ":"); ok && t != "" && m != "" {
		if strings.EqualFold(t, "glm") {
			t = "zcode"
		}
		toolName, modelName = t, m
	} else {
		toolName = name
	}
	if toolName == "codex" && !opt.DryRun {
		if err := codexSocketDiagnostic(); err != nil {
			return lnch, err
		}
	}
	// Keep the ycode catalog row as the alias's launch metadata. Its headless
	// template invokes genie, while its ACP declaration remains authoritative.
	lnch.Tool, lnch.ToolName = toolName, toolName

	tool, known := cat.Tool(toolName)
	if !opt.AllowRetired {
		if err := tool.CheckRetired(fleet.KindTool, tool.Name); err != nil {
			return lnch, err
		}
	}

	// genie has no effort flag; a declared effort travels in its environment.
	lnch.Env = append(lnch.Env, EffortEnv(toolName, lnch.Effort)...)

	// The model id is resolved AFTER the tool is known, because the id a model
	// answers to is a property of the TOOL: litellm wants `deepseek/deepseek-v4-pro`,
	// ycode wants the bare `deepseek-v4-pro`, agy wants `Gemini 3.1 Pro (High)`.
	// Resolving it first — as this used to — hands somebody the wrong string, and
	// a wrong model id is a dead binding that looks perfectly healthy right up
	// until an agent tries to speak.
	var boundBaseURL string // the bound model's endpoint, for the tool's launch env
	var boundContext int64  // the bound model's declared context window (0 = undeclared)
	var boundLocal bool     // the bound model is local-engine inference (door-served)
	var boundModelEnv []string
	if modelName != "" {
		lnch.Model, lnch.ModelName = modelName, modelName
		if m, ok := cat.Model(modelName); ok {
			if !opt.AllowRetired {
				if err := m.CheckRetired(fleet.KindModel, m.Name); err != nil {
					return lnch, err
				}
			}
			boundBaseURL, boundContext = m.BaseURL, m.ContextLength
			boundLocal = m.Kind == fleet.ModelKindLocal
			boundModelEnv = m.Env
			lnch.Model, lnch.ModelName = m.TargetFor(toolName), m.Name
			// genie -m accepts a registry key, then resolves provider IDs itself.
			// The ycode alias invokes genie too, so do not pass ycode's
			// provider-specific TargetFor value (for example, a bare DeepSeek ID).
			if toolName == YcodeToolName || toolName == "genie" {
				lnch.Model = m.Name
			}
			ref := tool.CredentialRefFor(m)
			if target := tool.CLI.Launch.CredentialEnv[ref]; target != "" {
				lnch.CredentialEnvAliases = map[string][]string{
					target: secrets.CredentialEnvNames(ref),
				}
			} else if len(tool.CLI.Launch.KeyEnv) > 0 && ref != "" {
				// The protocol's key name, whatever this model's ref is called.
				lnch.CredentialEnvAliases = make(map[string][]string, len(tool.CLI.Launch.KeyEnv))
				for _, target := range tool.CLI.Launch.KeyEnv {
					if target = strings.TrimSpace(target); target != "" {
						lnch.CredentialEnvAliases[target] = secrets.CredentialEnvNames(ref)
					}
				}
			} else {
				lnch.PreserveEnv = append(lnch.PreserveEnv, secrets.CredentialEnvNames(ref)...)
			}

		}
	}
	if namedAgent && !known {
		return lnch, fmt.Errorf("agent launch: agent %q names tool %q, which is not in the catalog (see `bashy tool list`)", name, toolName)
	}
	if known {
		if modelName == "" {
			// A bare tool uses its vendor default and native sign-in.
			lnch.NativeCredentialEnv = append(lnch.NativeCredentialEnv, secrets.NativeAgentCredentialNames(toolName)...)
		}
		if ref := tool.CLI.Launch.Auth.TokenRef; ref != "" {
			// A subscription CLI can also be launched outside delegate.
			lnch.NativeCredentialEnv = append(lnch.NativeCredentialEnv, secrets.CredentialEnvNames(ref)...)
		}
		lnch.Tool = tool.Binary()
		if err := resolveManaged(&lnch, tool); err != nil {
			return lnch, err
		}
		// F17: a tool that declares a minimum context window can ASK the
		// model door for it when the door serves the bound model from the
		// local engine — the base URL is rendered through a sticky binding
		// created with num_ctx (the `bashy llm sticky create --num-ctx` call),
		// so the tool asks without knowing the door exists. A door URL
		// already on a sticky binding is a frozen identity the door cannot
		// raise, and any other endpoint is not ours to reconfigure; there
		// F16's refusal below stays the authority.
		doorCtx := false
		if min := tool.CLI.Launch.MinContext; min > 0 && boundLocal {
			if key, rewritten, ok := fleet.DoorContextBinding(boundBaseURL, lnch.Model, min); ok {
				if !opt.DryRun {
					if err := ensureDoorContextBinding(key, lnch.Model, min); err != nil {
						return lnch, fmt.Errorf("agent launch: tool %q needs a context window of at least %d tokens; asking the model door for it: %w",
							tool.Name, min, err)
					}
				}
				boundBaseURL = rewritten
				doorCtx = true
			}
		}
		// The recipe's own launch env, after the managed install's pairs: the
		// bound model's id and endpoint for a tool that reads them from the
		// environment (names and values here are never credentials).
		vars := fleet.LaunchVars{Model: lnch.Model, BaseURL: boundBaseURL}
		if tool.UsesStateDir() {
			dir, err := ToolStateDir(tool.Name, lnch.ModelName, opt.DryRun)
			if err != nil {
				return lnch, err
			}
			vars.StateDir = dir
		}
		lnch.Env = append(lnch.Env, tool.LaunchEnv(vars)...)
		// Model-scoped env last: an opt-in provider route's own switches,
		// appended ONLY when the bound model declares them, so a native
		// launch (no model, or a native model with no env) is untouched.
		lnch.Env = append(lnch.Env, safeModelEnv(boundModelEnv)...)
		lnch.FailEvents = tool.CLI.Launch.EventsFail
		// A BOUND MODEL REFUSES ACP, and the caller falls to the rung below —
		// which delivers the model the way it always has.
		//
		// Unless acp_exec carries {model} (ycode), or the tool declares that its
		// session offers a choice of models (acp_session_model), there is no way to deliver one: the ACP-native tools
		// take no model flag: `opencode acp --model moonshot/kimi-k3` prints its help
		// instead of speaking the protocol (measured 2026-07-27 with a real
		// binding out of `bashy agent list`, not an invented one). So driving
		// opencode-kimi-k3 over ACP would exec byte-for-byte the same
		// `opencode acp` process as opencode-deepseek-v4-pro, and all four
		// opencode agents — L2 through L3 — would collapse into whatever model
		// that install happens to be configured for.
		//
		// That is the fleet-evidence invariant violated exactly: `--min-band 3`
		// would be SATISFIED BY THE ABSENCE of any check. A slower transport is a
		// cost; a band that silently lies is a defect. So ACP serves tool-level
		// bindings only, and a tool:model binding takes a rung that can honour it.
		//
		// A tool that receives its model through the launch env or setup
		// (cli.launch.env / setup carry {model}) is the exception: the binding
		// travels outside the protocol, so ACP honours it.
		if opt.ACP && lnch.Model != "" && !tool.ACPDeliversModel() {
			return lnch, fmt.Errorf("agent launch: %q binds model %q, which cannot be delivered over ACP — tool %q has no {model} in acp_exec and does not declare acp_session_model; use a rung that can carry it",
				name, lnch.Model, tool.Name)
		}
		if min := tool.CLI.Launch.MinContext; min > 0 && !doorCtx && boundContext > 0 && boundContext < min {
			return lnch, fmt.Errorf("agent launch: tool %q needs a context window of at least %d tokens, but model %q declares %d; bind a model with a larger window (or raise context_length if the server is configured for more)",
				tool.Name, min, lnch.ModelName, boundContext)
		}
		opt.Unsafe = tool.CLI.Launch.Unsafe
		env, err := finalizeEnv(tool.Name, lnch.Env, opt)
		if err != nil {
			return lnch, err
		}
		lnch.Env = env
		if lnch.Model != "" && !tool.TakesModel() && !(opt.ACP && tool.ACPDeliversModel()) {
			return lnch, fmt.Errorf("agent launch: tool %q cannot select a model, so %q is a label, not a selection (its launch template has no %s)",
				tool.Name, name, fleet.ModelToken)
		}
		// The ACP launch resolves from its own template and returns here: it has
		// no workspace preflight (that is a headless, prompt-carrying command) and
		// no prompt in argv at all — an ACP prompt travels in the session.
		if opt.ACP {
			bin, args, ok := ACPArgv(tool, lnch.Model)
			if !ok {
				return lnch, fmt.Errorf("agent launch: %q cannot be driven over ACP — tool %q declares no ACP launch (acp_exec)", name, tool.Name)
			}
			out, err := FinalizeArgs(tool.Name, args, opt)
			if err != nil {
				return lnch, err
			}
			// bin is tool.Binary(), which lnch.Tool already is — unless the
			// tool is managed, in which case lnch.Tool is the pin's path.
			if lnch.ManagedTool == nil && !lnch.overridden {
				lnch.Tool = bin
			}
			lnch.Args, lnch.TakesPrompt = out, false
			if tool.CLI.Launch.ACPTurns != nil {
				return lnch, applyACPTurns(&lnch, tool, vars)
			}
			return lnch, applySetup(&lnch, tool, vars)
		}
		render := func(m string) ([]string, bool) {
			return tool.ArgvPrefixWithWorkspace(opt.Workspace, m)
		}
		if opt.Steer {
			render = func(m string) ([]string, bool) {
				return tool.SteerArgvPrefixWithWorkspace(opt.Workspace, m)
			}
		} else if opt.Fork {
			session := opt.Session
			render = func(m string) ([]string, bool) {
				return tool.ForkArgvPrefixWithWorkspace(opt.Workspace, m, session)
			}
		}
		if args, ok := render(lnch.Model); ok {
			for i := range args {
				args[i] = strings.ReplaceAll(args[i], fleet.StateDirToken, vars.StateDir)
			}
			if tool.Name == "claude" && opt.Shaping && !opt.ReadOnly && !opt.Steer && !opt.Fork {
				args = claudeShapingArgs(args)
			}
			out, err := FinalizeArgs(tool.Name, args, opt)
			if err != nil {
				return lnch, err
			}
			lnch.Args = out
			if preflight, ok := tool.WorkspacePreflightArgv(opt.Workspace, lnch.Model, workspacePreflightPrompt); ok {
				preflightArgs, err := FinalizeArgs(tool.Name, preflight[1:], opt)
				if err != nil {
					return lnch, err
				}
				lnch.WorkspacePreflight = append([]string{preflight[0]}, preflightArgs...)
			}
			lnch.TakesPrompt = !opt.Steer || tool.SteerTakesPrompt()
			if opt.DisableConnectors && !opt.Steer && !opt.ACP {
				ApplyConnectorOff(&lnch)
			}
			return lnch, applySetup(&lnch, tool, vars)
		}
		if opt.Steer {
			return lnch, fmt.Errorf("agent launch: %q cannot be steered — tool %q declares no interactive launch (steer_exec). "+
				"Its headless launch is a one-shot: it runs the prompt and exits, so there is nothing to interrupt", name, tool.Name)
		}
		if opt.Fork {
			return lnch, fmt.Errorf("agent launch: %q cannot be forked — tool %q declares no fork_exec (a headless, non-mutating context fork). "+
				"delegate self should have detected this and started a fresh instance instead", name, tool.Name)
		}
	}

	if lnch.Model != "" {
		return lnch, fmt.Errorf("agent launch: no launch template for tool %q, so model %q cannot be passed to it; add it with `bashy tool add`",
			toolName, modelName)
	}

	// Neither can an ACP launch, and for the same reason the steer guard below
	// spells out: below this line there is no catalog entry, so no acp_exec, and
	// the seeded-profile fallback would hand back a headless argv for a caller
	// that is about to speak JSON-RPC at it.
	if opt.ACP {
		return lnch, fmt.Errorf("agent launch: %q cannot be driven over ACP — tool %q is not in the catalog, "+
			"so there is no ACP launch to resolve (see `bashy tool list`)", name, toolName)
	}

	// A STEER cannot be resolved from a fallback.
	//
	// Below this line is the unknown-tool path: no catalog entry, so no launch
	// template, so no `steer_exec` — we are guessing an argv from a seeded profile
	// or from nothing at all. That guess is a reasonable headless one-shot (it is
	// how you run an agent CLI the registry has never heard of), and it is a
	// catastrophic steerable session: the caller would get a process that exits
	// immediately and a control socket nobody is listening on, and every symptom
	// would look like success.
	//
	// This was the bug. `known` is false here, so the "cannot be steered" check
	// above never ran, and opt.Steer fell straight through to a headless argv —
	// a steerable session resolved by the ABSENCE of a tool definition.
	if opt.Steer {
		if !known {
			return lnch, fmt.Errorf("agent launch: %q cannot be steered — tool %q is not in the catalog, "+
				"so there is no interactive launch to resolve (see `bashy tool list`)", name, toolName)
		}
		return lnch, fmt.Errorf("agent launch: %q cannot be steered — tool %q declares no interactive launch (steer_exec)", name, toolName)
	}

	prof := SeededProfiles[toolName]
	base := append([]string{}, prof.Args...)
	if len(prof.UnsafeArgs) > 0 {
		if ok, _ := UnsafeLaunchAllowedFor(opt); ok {
			if prof.UnsafeArgsAfter {
				base = append(base, prof.UnsafeArgs...)
			} else {
				base = append(append([]string{}, prof.UnsafeArgs...), base...)
			}
		}
	}
	out, err := FinalizeArgs(toolName, base, opt)
	if err != nil {
		return lnch, err
	}
	lnch.Args = out
	lnch.TakesPrompt = true // a headless one-shot always takes its prompt on the command line
	if opt.DisableConnectors && !opt.Steer && !opt.ACP {
		ApplyConnectorOff(&lnch)
	}
	return lnch, nil
}

func claudeShapingArgs(args []string) []string {
	for _, arg := range args {
		if arg == "--permission-mode" || strings.HasPrefix(arg, "--permission-mode=") {
			return args
		}
	}
	args = slices.DeleteFunc(args, func(arg string) bool {
		return arg == "--dangerously-skip-permissions"
	})
	return append([]string{"--permission-mode", "acceptEdits"}, args...)
}

const UnsafeLaunchEnv = "BASHY_ALLOW_UNSAFE_AGENT_LAUNCH"

var Containerized = func() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}

func UnsafeLaunchAllowed() (bool, string) { return UnsafeLaunchAllowedFor(Options{}) }

// UnsafeLaunchAllowedFor is UnsafeLaunchAllowed with the request's own
// containment probe (opt.Containerized), so concurrent callers never need to
// mutate the package-level Containerized.
func UnsafeLaunchAllowedFor(opt Options) (bool, string) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(UnsafeLaunchEnv))) {
	case "", "0", "false", "off", "no":
	default:
		return true, UnsafeLaunchEnv + " is set"
	}
	if opt.containerized() {
		return true, "running inside a container"
	}
	return false, ""
}

var UnsafeLaunchFlags = map[string]string{
	"--dangerously-skip-permissions":             "disables the agent's approval gate",
	"--dangerously-bypass-approvals-and-sandbox": "disables the agent's approval gate AND its sandbox",
	"--yolo":            "disables the agent's approval gate",
	"--yes-always":      "auto-confirms every action, disabling the agent's approval gate",
	"--auto":            "auto-approves the agent's permission requests",
	"--allow-all":       "disables Copilot tool, URL and path approval",
	"--allow-all-tools": "auto-approves Copilot tools",
	"--always-approve":  "auto-approves Grok tool executions",

	// ycode's own. It belongs here for the same reason as everyone else's: the
	// guard must REFUSE it on an uncontained host, and ReadOnly must STRIP it so a
	// judge or a meeting participant cannot touch the thing it is reviewing.
	//
	// It was missing, and the omission was invisible in the only way that matters:
	// ycode's exec template never passed it either, so nothing ever tripped the
	// guard and nothing ever looked wrong. The model would work out the answer,
	// discover it had no write permission, print the code into its reply, and exit
	// 0. Measured in a three-harness bake-off — ycode produced a correct
	// implementation and wrote NOTHING to disk, and it said so:
	//
	//   "I have the implementation ready, but I don't have workspace-write
	//    permissions in this environment to write the file."
	"--danger-skip-permissions": "disables the agent's approval gate",
}

// UnsafeLaunchValues are flags that are unsafe only with a particular VALUE,
// given either as two tokens (`--mode yolo`) or one (`--mode=yolo`). A single-
// token table cannot see them: zcode's `--mode yolo` passed the guard and
// ReadOnly untouched because neither token alone is a kill-switch.
var UnsafeLaunchValues = map[string]map[string]string{
	"--sandbox": {"danger-full-access": "disables the agent's sandbox"},
	"--mode":    {"yolo": "disables the agent's approval gate"},
}

// unsafeAt reports whether args[i] begins an unsafe flag: its display spelling,
// the reason, and how many tokens it spans (1 or 2).
func unsafeAt(args []string, i int) (string, string, int, bool) {
	return unsafeAtWith(fleet.ToolUnsafe{}, args, i)
}

// unsafeAtWith is unsafeAt plus a tool's declared value-qualified flags. A
// declaration can only add to the core tables.
func unsafeAtWith(spec fleet.ToolUnsafe, args []string, i int) (string, string, int, bool) {
	if a, why, span, ok := unsafeAtCore(args, i); ok {
		return a, why, span, true
	}
	a := args[i]
	if flag, val, ok := strings.Cut(a, "="); ok {
		if slices.Contains(spec.Values[flag], val) {
			return a, "disables the agent's approval gate (declared by the tool)", 1, true
		}
		return "", "", 0, false
	}
	if vals, ok := spec.Values[a]; ok && i+1 < len(args) && slices.Contains(vals, args[i+1]) {
		return a + " " + args[i+1], "disables the agent's approval gate (declared by the tool)", 2, true
	}
	return "", "", 0, false
}

func unsafeAtCore(args []string, i int) (string, string, int, bool) {
	a := args[i]
	if why, ok := UnsafeLaunchFlags[a]; ok {
		return a, why, 1, true
	}
	if flag, val, ok := strings.Cut(a, "="); ok {
		if why, bad := UnsafeLaunchValues[flag][val]; bad {
			return a, why, 1, true
		}
		return "", "", 0, false
	}
	if vals, ok := UnsafeLaunchValues[a]; ok && i+1 < len(args) {
		if why, bad := vals[args[i+1]]; bad {
			return a + " " + args[i+1], why, 2, true
		}
	}
	return "", "", 0, false
}

// UnsafeFlag reports the first approval or sandbox kill-switch in args. Unlike
// GuardUnsafeArgs it has no opt-in: it is for a caller that never accepts one.
func UnsafeFlag(spec fleet.ToolUnsafe, args []string) (flag, why string, found bool) {
	for i := range args {
		if a, why, _, bad := unsafeAtWith(spec, args, i); bad {
			return a, why, true
		}
	}
	return "", "", false
}

func unsafeRefusal(tool, a, why string) error {
	return fmt.Errorf(`agent launch: refusing to launch %q with %s

%s, giving it unattended full access to this machine - and nothing here is
containing it. Choose one:

  - contain it     run the fleet inside a container (e.g. bashy podman), or
  - accept it      %s=1 (explicit, logged risk acceptance)`,
		tool, a, why, UnsafeLaunchEnv)
}

func GuardUnsafeArgs(tool string, args []string) error {
	return GuardUnsafeArgsFor(tool, args, Options{})
}

// GuardUnsafeArgsFor is GuardUnsafeArgs with the request's own containment
// probe (opt.Containerized).
func GuardUnsafeArgsFor(tool string, args []string, opt Options) error {
	if ok, _ := UnsafeLaunchAllowedFor(opt); ok {
		return nil
	}
	for i := range args {
		a, why, _, bad := unsafeAtWith(opt.Unsafe, args, i)
		if !bad {
			continue
		}
		return unsafeRefusal(tool, a, why)
	}
	return nil
}

func FinalizeArgs(tool string, args []string, opt Options) ([]string, error) {
	// "allowed" = the operator has EXPLICITLY accepted unattended full access —
	// the --yolo flag (opt.AllowUnsafe), $BASHY_ALLOW_UNSAFE_AGENT_LAUNCH, or a
	// container. When so, the approval gate stays OFF (keep the kill-switches): a
	// session supervised REMOTELY via steer cannot answer a prompt at a terminal
	// nobody is sitting at, and the uncontained-host guard has nothing to refuse.
	// The operator chose full-access Codex launches as Bashy's default. This
	// authorization applies to every launch surface that resolves here, including
	// headless invoke and attended/steerable chat. An explicit safe sandbox or a
	// read-only reviewer still takes precedence.
	allowed := unsafeAccepted(tool, opt)
	switch {
	case opt.ReadOnly:
		args = readOnlyArgsWith(opt.Unsafe, tool, args) // a reviewer must never write — always strip
		at := len(args)
		if at > 0 && slices.Contains([]string{"-p", "--prompt", "--message"}, args[at-1]) {
			at-- // the prompt comes right after its flag
		}
		args = slices.Insert(args, at, opt.Unsafe.ReadOnlyArgs...)
	case gateStaysOn(opt, allowed):
		args = stripKillSwitchesWith(opt.Unsafe, args) // --no-yolo, or a human at the terminal: approval gate ON
	}
	args = ApplySandbox(tool, args, opt)
	args = applyWritableRoots(tool, args, opt.WritableRoots)
	args = normalizeUnsafeFlagsWith(opt.Unsafe, tool, args)
	if opt.DryRun {
		return args, nil
	}
	if !allowed {
		if err := GuardUnsafeArgsFor(tool, args, opt); err != nil {
			return nil, err
		}
	}
	return args, nil
}

// gateStaysOn reports a launch that must ask before it acts.
func gateStaysOn(opt Options, allowed bool) bool {
	return opt.DenyUnsafe && !opt.AllowUnsafe || opt.Attended && !allowed
}

// finalizeEnv is FinalizeArgs for a tool whose approval gate is not a flag: an
// environment variable (dsh), or a one-shot launch that never asks (kimi -p).
func finalizeEnv(tool string, env []string, opt Options) ([]string, error) {
	allowed := unsafeAccepted(tool, opt)
	safe := opt.ReadOnly || gateStaysOn(opt, allowed)
	if opt.Unsafe.OneShot && !opt.ACP && !opt.Steer {
		if safe {
			return nil, fmt.Errorf("agent launch: %q cannot run a single prompt read-only or with approval: that launch runs every action without asking. "+
				"Choose another agent for this (bashy agent list)", tool)
		}
		if !allowed && !opt.DryRun {
			return nil, unsafeRefusal(tool, "its one-shot launch", "runs every action without asking")
		}
	}
	out := slices.Clone(env)
	for _, key := range slices.Sorted(maps.Keys(opt.Unsafe.Env)) {
		spec, want := opt.Unsafe.Env[key], ""
		switch {
		case opt.ReadOnly:
			want = spec.ReadOnly
		case safe:
			want = spec.Ask
		case !allowed && !opt.DryRun:
			for _, kv := range env {
				if k, val, _ := strings.Cut(kv, "="); k == key && val != spec.ReadOnly && val != spec.Ask {
					return nil, unsafeRefusal(tool, kv, "disables the agent's approval gate")
				}
			}
		}
		if want != "" {
			out = slices.DeleteFunc(out, func(kv string) bool { return strings.HasPrefix(kv, key+"=") })
			out = append(out, key+"="+want)
		}
	}
	return out, nil
}

// unsafeAccepted reports whether the operator accepted unattended full access.
func unsafeAccepted(tool string, opt Options) bool {
	codexDefaultYolo := tool == "codex" && !opt.ReadOnly &&
		(strings.TrimSpace(opt.Sandbox) == "" || strings.TrimSpace(opt.Sandbox) == "danger-full-access")
	allowed := opt.AllowUnsafe || codexDefaultYolo
	if !allowed {
		allowed, _ = UnsafeLaunchAllowedFor(opt)
	}
	if opt.DenyUnsafe && !opt.AllowUnsafe {
		allowed = false // the command-line refusal outranks containment, env and tool defaults
	}
	return allowed
}

// applyWritableRoots extends only an explicitly selected workspace-write profile.
// --add-dir is additive: a second writable_roots config would replace the
// recipe's .git and managed build-cache grants instead of extending them.
func applyWritableRoots(tool string, args, roots []string) []string {
	if tool != "codex" || !ContainsArgSequence(args, []string{"--sandbox", "workspace-write"}) {
		return args
	}
	seen := make(map[string]bool)
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--add-dir" {
			seen[args[i+1]] = true
		}
	}
	for _, root := range roots {
		if strings.TrimSpace(root) == "" || seen[root] {
			continue
		}
		args = append(args, "--add-dir", root)
		seen[root] = true
	}
	return args
}

// StripKillSwitches removes ONLY the auto-approve kill-switch flags
// (--dangerously-skip-permissions and kin), leaving write capability and the
// tool's sandbox default intact. It is the attended-session transform: a human
// is present, so the tool's own approval gate should be ON (prompting the human)
// rather than skipped — which also means the uncontained-host guard has nothing
// to refuse. A `--sandbox danger-full-access` pair is downgraded to the tool's
// default (drop both tokens), since that too disables containment.
func StripKillSwitches(tool string, args []string) []string {
	return stripKillSwitchesWith(fleet.ToolUnsafe{}, args)
}

func stripKillSwitchesWith(spec fleet.ToolUnsafe, args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if _, _, span, unsafe := unsafeAtWith(spec, args, i); unsafe {
			out = append(out, safeInstead(args[i:i+span], false)...)
			i += span - 1 // drop a value too; the tool falls back to its default
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// safeInstead names what replaces a removed kill-switch when leaving it out is
// not safe. zcode runs a one-shot prompt in yolo mode unless another mode is
// named, so removing `--mode yolo` alone kept its full access: plan writes
// nothing, build asks (and a prompt nobody can answer is refused).
func safeInstead(removed []string, readOnly bool) []string {
	switch strings.Join(removed, "=") {
	case "--mode=yolo":
		if readOnly {
			return []string{"--mode", "plan"}
		}
		return []string{"--mode", "build"}
	}
	return nil
}

func ReadOnlyArgs(tool string, args []string) []string {
	return readOnlyArgsWith(fleet.ToolUnsafe{}, tool, args)
}

func readOnlyArgsWith(spec fleet.ToolUnsafe, tool string, args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] != "--sandbox" {
			if _, _, span, unsafe := unsafeAtWith(spec, args, i); unsafe {
				out = append(out, safeInstead(args[i:i+span], true)...)
				i += span - 1
				continue
			}
		}
		if args[i] == "--sandbox" && i+1 < len(args) {
			out = append(out, "--sandbox", "read-only")
			i++
			continue
		}
		out = append(out, args[i])
	}
	if tool == "codex" && !containsArg(out, "--sandbox") {
		out = append(out, "--sandbox", "read-only")
	}
	return out
}

func ApplySandbox(agent string, args []string, opt Options) []string {
	if agent == "codex" {
		if opt.ReadOnly {
			return replaceSandboxMode(args, "read-only")
		}
		sb := strings.TrimSpace(opt.Sandbox)
		switch {
		case sb == "danger-full-access":
			return replaceSandboxFlag(args, "--dangerously-bypass-approvals-and-sandbox")
		case sb == "" && opt.DenyUnsafe && !opt.AllowUnsafe:
			// --no-yolo outranks codex's full-access default: leave codex its
			// own approval gate and sandbox (the bypass was already stripped).
			return args
		case sb != "":
			// An explicit safe sandbox override also removes a stale bypass
			// flag from a host-local profile. Supplying both makes the bypass
			// win, which would turn a requested read-only/workspace-write launch
			// into full host access.
			return replaceSandboxMode(args, sb)
		default:
			// Codex starts with its approval gate and sandbox disabled by default.
			// This also replaces a workspace-write flag from a fleet template.
			return replaceSandboxFlag(args, "--dangerously-bypass-approvals-and-sandbox")
		}
	}
	return args
}

// prefsEnv projects the agent's declared reader preferences (model, tool and
// agent layers) into BASHY_PREFS for the launched child, so the child's output
// sink resolves the same budget/view the registry declares. A BASHY_PREFS the
// launcher already set (an explicit operator choice) is never overwritten, and
// nothing is added when the agent declares no preferences. Band and bashy
// defaults are not projected: the child derives those itself.
func prefsEnv(base []string, nick string) []string {
	for _, kv := range base {
		if strings.HasPrefix(kv, fleet.EnvBashyPrefs+"=") {
			return base
		}
	}
	cat := NewCatalog()
	if cat == nil {
		return base
	}
	a, t, m, err := cat.Binding(nick)
	if err != nil {
		return base
	}
	var declared fleet.ReaderPrefs
	for _, p := range []fleet.ReaderPrefs{m.Prefs, t.Prefs, a.Prefs} {
		declared = p.Merge(declared)
	}
	if declared.IsEmpty() {
		return base
	}
	data, err := json.Marshal(declared)
	if err != nil {
		return base
	}
	return append(base[:len(base):len(base)], fleet.EnvBashyPrefs+"="+string(data))
}

// launcherMark reports a variable that says which agent session the launcher
// runs in. A child that inherits it is taken for its launcher. The person's
// own settings for a tool (CLAUDE_CONFIG_DIR, CLAUDE_CODE_USE_*) are not marks.
func launcherMark(kv string) bool {
	name, _, _ := strings.Cut(kv, "=")
	for _, p := range []string{"CLAUDE_CODE_SESSION_", "CLAUDE_CODE_CHILD_", "CLAUDE_CODE_MESSAGING_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return name == "CLAUDE_PID" || name == "CLAUDE_CODE_EXECPATH" || slices.Contains(fleet.MarkerEnvs(), name)
}

// WithoutStarterName takes out of env what names the session that starts
// another: its agent name in every variable a name is read from, its instance
// and its session claim. A started session gets its own name from its start, or
// none. The person's name in BASHY_PRINCIPAL stays: it names who the work is
// for, not a session.
//
// Where the starter was an agent, the result names the started session
// fleet.UnnamedAgent until its start gives it a name of its own (PrincipalEnv),
// so a session started without a name is never taken for the person. Where
// the starter was the person nothing is added.
func WithoutStarterName(env []string) []string {
	agent := false
	out := slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		switch name, value, _ := strings.Cut(kv, "="); name {
		case "BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "WEAVE_CONDUCTOR", InstanceEnv, InstanceUUIDEnv:
			agent = agent || strings.TrimSpace(value) != ""
			return true
		case "BASHY_AGENT_BINDING", InstanceFamilyEnv, InstanceLabelEnv, SessionClaimEnv:
			return true
		case "BASHY_PRINCIPAL":
			if strings.HasPrefix(strings.TrimSpace(value), "dhnt:agent/") {
				agent = true
				return true
			}
		}
		return false
	})
	if !agent {
		return out
	}
	return append(out,
		"BASHY_AGENT="+fleet.UnnamedAgent,
		"BASHY_AGENT_ID="+fleet.UnnamedAgent,
		"BASHY_PRINCIPAL=dhnt:agent/"+fleet.UnnamedAgent,
	)
}

// WithOwnName gives a started session the name its start chose, in place of
// fleet.UnnamedAgent wherever WithoutStarterName put that. An empty name
// changes nothing. BASHY_AGENT is always set to the name.
func WithOwnName(env []string, name string) []string {
	if name = strings.TrimSpace(name); name == "" {
		return env
	}
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		key, _, _ := strings.Cut(kv, "=")
		switch {
		case key == "BASHY_AGENT":
		case !unnamedEntry(kv):
			out = append(out, kv)
		case key == "BASHY_PRINCIPAL":
			out = append(out, key+"=dhnt:agent/"+name)
		default:
			out = append(out, key+"="+name)
		}
	}
	return append(out, "BASHY_AGENT="+name)
}

// unnamedEntry reports a name variable that holds fleet.UnnamedAgent.
func unnamedEntry(kv string) bool {
	switch name, value, _ := strings.Cut(kv, "="); name {
	case "BASHY_AGENT", "BASHY_AGENT_ID", "WEAVE_AGENT", "BASHY_PRINCIPAL":
		return fleet.IsUnnamedAgent(value)
	}
	return false
}

func PrincipalEnv(base []string, l Launch) []string {
	// The gateway ceiling follows children. The initiating account does not.
	base = slices.DeleteFunc(slices.Clone(base), func(kv string) bool {
		return strings.HasPrefix(kv, "BASHY_GATEWAY_CALLER=") || strings.HasPrefix(kv, "BASHY_GATEWAY_CLIENT=")
	})
	if !l.Named() {
		return base
	}
	base = prefsEnv(base, l.Nick)
	out := make([]string, 0, len(base)+4)
	for _, kv := range base {
		switch {
		case strings.HasPrefix(kv, "BASHY_PRINCIPAL="),
			strings.HasPrefix(kv, "BASHY_AGENT_ID="),
			strings.HasPrefix(kv, "BASHY_AGENT_BINDING="),
			unnamedEntry(kv), // the launch names the session: see WithoutStarterName
			launcherMark(kv):
		default:
			out = append(out, kv)
		}
	}
	out = append(out,
		"BASHY_PRINCIPAL=dhnt:agent/"+l.Nick,
		"BASHY_AGENT_ID="+l.Nick,
	)
	if b := l.Binding(); b != "" {
		out = append(out, "BASHY_AGENT_BINDING="+b)
	}
	return out
}

type launchKey struct{}

func WithLaunch(ctx context.Context, l Launch) context.Context {
	return context.WithValue(ctx, launchKey{}, l)
}

func LaunchFrom(ctx context.Context) (Launch, bool) {
	l, ok := ctx.Value(launchKey{}).(Launch)
	return l, ok
}

// Per-run agent store isolation.
//
// ycode locks its data directory: a second ycode process pointed at the same
// store dies on launch with "storage ... is locked by another ycode process".
// An orchestrator that runs N agents concurrently (weave workers, parallel chat
// sessions) must therefore give each ycode run its OWN store, or it inherits a
// hidden per-tool concurrency limit of 1 — exactly the bug two weave workers
// hit, where each worker got an isolated git workspace but they still shared one
// global data store.
//
// ycode names the knobs: YCODE_DATA_DIR (just the store) and YCODE_HOME (the
// whole tree). This helper derives a per-run YCODE_DATA_DIR so the operator
// never has to know it exists. It lives in agentlaunch — the shared launch
// layer — so every launch surface (weave start, bashy chat, coach) applies the
// SAME rule rather than each growing its own copy that would drift. The
// related #160 (env not reaching a coach-launched child) is the same family of
// "two env-construction paths diverged" bug; centralizing this here keeps this
// fix from being the third.

// YcodeToolName is the fleet registry tool name ycode is keyed under. The
// per-run store injection is gated on the TOOL, not an agent nickname or a
// hardcoded argv sniff, so a non-ycode tool is untouched and any ycode binding
// (every nickname on tool=ycode) qualifies.
const YcodeToolName = "ycode"

// The two ycode environment knobs a launcher may set to relocate the store. An
// operator who set either one already has made a deliberate choice; a launcher
// must NEVER override it (it would silently relocate or collide their store).
const (
	YcodeDataDirEnv = "YCODE_DATA_DIR"
	YcodeHomeEnv    = "YCODE_HOME"
)

// YcodeDataDir derives a per-run data directory for a ycode-family agent, so two
// concurrently-launched ycode workers do not share one locked store.
//
// It returns "" (inject nothing) when:
//   - the launch is not a ycode tool — non-ycode tools are left untouched;
//   - stateDir or runID is empty — no stable identity to derive from;
//   - the operator already set YCODE_DATA_DIR or YCODE_HOME in parentEnv — a
//     deliberate choice is never overridden (this is why the bug is invisible
//     to an operator who happened to set one: their binding keeps working).
//
// The returned path is stateDir + runID-derived: stable across a --resume of
// the SAME run (a resumed run reuses its store rather than orphaning a new one
// every time), and distinct between two DIFFERENT runs. The caller MUST pass an
// out-of-tree stateDir (e.g. the weave queue dir, or a ~/.bashy state dir) —
// never the agent's git workspace, or the store pollutes the tree and the diff.
func YcodeDataDir(parentEnv []string, l Launch, stateDir, runID string) string {
	if l.ToolName != YcodeToolName {
		return ""
	}
	stateDir = strings.TrimSpace(stateDir)
	runID = strings.TrimSpace(runID)
	if stateDir == "" || runID == "" {
		return ""
	}
	if envHasName(parentEnv, YcodeDataDirEnv) || envHasName(parentEnv, YcodeHomeEnv) {
		return ""
	}
	return filepath.Join(stateDir, "agent-data", "ycode-"+sanitizeRunID(runID))
}

// ApplyYcodeDataDir appends YCODE_DATA_DIR to env when YcodeDataDir derives a
// path for this launch, and returns env unchanged otherwise. An existing entry
// is never duplicated or overwritten. parentEnv is the launcher's own (pre-scrub)
// environment, used only to honor an operator-set value.
func ApplyYcodeDataDir(env, parentEnv []string, l Launch, stateDir, runID string) []string {
	dir := YcodeDataDir(parentEnv, l, stateDir, runID)
	if dir == "" || envHasName(env, YcodeDataDirEnv) {
		return env
	}
	return append(env, YcodeDataDirEnv+"="+dir)
}

var runIDSep = strings.NewReplacer(
	string(filepath.Separator), "_",
	string(os.PathListSeparator), "_",
	" ", "_",
)

// sanitizeRunID flattens a run identity into a single path component so a
// caller-supplied id (an issue number, a "tool-pid" session handle) can never
// escape the agent-data/<name> slot or collide with a sibling directory.
func sanitizeRunID(id string) string {
	s := runIDSep.Replace(id)
	s = strings.Trim(s, "-_.")
	if s == "" {
		s = "run"
	}
	return s
}

// envHasName reports whether env contains a NAME=... entry for name. Shared by
// the store-isolation helpers; values are never inspected.
func envHasName(env []string, name string) bool {
	prefix := name + "="
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return true
		}
	}
	return false
}

// SendControlFrame is agentpty.SendSystemFrame.
//
// This package used to carry its own copy of the transport — the same twenty
// lines, dialling the same socket, with the same file fallback. Two copies of one
// protocol is one protocol that will drift, and the comment in agentpty explaining
// why they were kept apart ("a terminal does not need to know what claude is") had
// the dependency backwards: agentpty depends on nothing, so anyone may import IT.
func SendControlFrame(path, frame string) error {
	return agentpty.SendSystemFrame(path, frame)
}

func SendControlLine(path, line string) error {
	return SendControlFrame(path, line+"\n")
}

func SendJSONControl(path string, command, ack any, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	conn, err := net.DialTimeout("unix", path, timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(command); err != nil {
		return err
	}
	if ack == nil {
		return nil
	}
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	return json.NewDecoder(conn).Decode(ack)
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func replaceSandboxFlag(args []string, flag string) []string {
	out := make([]string, 0, len(args)+1)
	for i := 0; i < len(args); i++ {
		if args[i] == "--sandbox" {
			if i+1 < len(args) {
				i++
			}
			continue
		}
		// A host-local tool override may already carry the canonical bypass
		// flag. AllowUnsafe is a policy transform, not a second request to the
		// CLI, so normalize it to one occurrence. Codex rejects duplicates.
		if args[i] == flag {
			continue
		}
		out = append(out, args[i])
	}
	return append(out, flag)
}

func replaceSandboxMode(args []string, mode string) []string {
	out := make([]string, 0, len(args)+2)
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--sandbox":
			if i+1 < len(args) {
				i++
			}
		case "--dangerously-bypass-approvals-and-sandbox":
			// The explicit sandbox mode supersedes the bypass.
		default:
			out = append(out, args[i])
		}
	}
	return append(out, "--sandbox", mode)
}

var canonicalUnsafeFlag = map[string]string{
	"codex":    "--dangerously-bypass-approvals-and-sandbox",
	"claude":   "--dangerously-skip-permissions",
	"agy":      "--dangerously-skip-permissions",
	"opencode": "--auto",
	"muse":     "--yolo",
}

// normalizeUnsafeFlags makes a fleet template's dangerous-permission request
// valid for the selected CLI. Local overrides survive baseline upgrades, so an
// old template can otherwise combine a former spelling with a newly applied
// one. Keep at most one canonical flag and discard another tool's spelling.
func normalizeUnsafeFlags(tool string, args []string) []string {
	return normalizeUnsafeFlagsWith(fleet.ToolUnsafe{}, tool, args)
}

// normalizeUnsafeFlagsWith prefers the tool's declared canonical spelling;
// canonicalUnsafeFlag is the fallback for a tool that declares none.
func normalizeUnsafeFlagsWith(spec fleet.ToolUnsafe, tool string, args []string) []string {
	canonical := strings.TrimSpace(spec.Canonical)
	if canonical == "" {
		canonical = canonicalUnsafeFlag[tool]
	}
	seen := make(map[string]bool)
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg, _, span, unsafe := unsafeAtWith(spec, args, i)
		if !unsafe || span != 1 || arg != args[i] || strings.Contains(arg, "=") {
			// Value-qualified flags (`--mode yolo`, `--sandbox ...`) are a tool's
			// own spelling, not an interchangeable kill-switch: keep them as is.
			out = append(out, args[i])
			continue
		}
		if canonical != "" && arg != canonical {
			continue
		}
		if seen[arg] {
			continue
		}
		seen[arg] = true
		out = append(out, arg)
	}
	return out
}

var ErrNoAgent = errors.New("agent launch: not an agent")

// RegistrationRefusal is the shared fail-closed answer for a launch identity no
// `bashy agent` record owns.
//
// IT IS NOT USED HERE, deliberately. Resolution lets an unregistered binding
// LAUNCH: weave's TestUnNicknamedBindingIsNotAPrincipal pins that `aider:opus`
// runs and simply is not stamped as a principal, and weaveAgentEnv returns the
// base environment unchanged for it. That is the codebase's own answer to
// "registration precedes use", and it is a better one than refusing the launch:
// registration gates IDENTITY, not EXECUTION. An unregistered binding is a
// command; it just cannot be addressed, which is exactly the property that
// matters.
//
// So the refusal belongs at the call sites that REQUIRE an identity — a chat
// session that is addressable and keeps a conversation store, or a roster entry
// — and nowhere else. It names the rejected spelling AND the exact
// command that fixes it, deriving tool and model from a tool:model spelling so
// the suggestion is usable rather than generic.
func RegistrationRefusal(name string) error {
	name = strings.TrimSpace(name)
	tool, model, bound := strings.Cut(name, ":")
	if !bound || tool == "" || model == "" {
		tool, model = name, "<model>"
	}
	return fmt.Errorf("agent launch: %q is not a registered Bashy agent; register it before launching:\n  bashy agent add %s --tool %s --model %s",
		name, name, tool, model)
}

// safeModelEnv keeps only the provider-route switches a model record may set.
// A model can come from a shared or org ring, so its env must never carry a
// credential (those are granted, never declared) nor steer bashy itself — a
// BASHY_*/WEAVE_* name could, for example, accept the unsafe-launch risk on the
// operator's behalf. Malformed pairs are dropped.
func safeModelEnv(env []string) []string {
	var out []string
	for _, kv := range secrets.ScrubAgentEnv(env) {
		name, _, ok := strings.Cut(kv, "=")
		upper := strings.ToUpper(strings.TrimSpace(name))
		if !ok || upper == "" || strings.HasPrefix(upper, "BASHY_") || strings.HasPrefix(upper, "WEAVE_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}
