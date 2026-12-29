package fleet

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/core/assetring"
	"gopkg.in/yaml.v3"
)

// Entry kinds — the noun a name resolves to.
const (
	KindTool   = "tool"
	KindModel  = "model"
	KindAgent  = "agent"
	KindPerson = "person"
	KindHost   = "host"
	// KindSkill is held by pkg/skills (a folder per entry), which supplies
	// its own Storage; the table knows the kind, not its records.
	KindSkill = "skill"
	// KindCommand is the registered-command noun (`bashy commands add`): a
	// host asset whose FACET is an action (docs/bashy-action-model.md). It is
	// the sixth fleet noun and the only one with no embedded ring — bashy
	// ships the mechanism, never a catalog of commands.
	KindCommand = "command"
	// KindApp is the registered-app noun (`bashy app add`): a local web
	// server tiled by the Apps console. Like commands, no embedded ring.
	KindApp = "app"
	// KindResource is the registered-resource noun (`bashy resource add`):
	// the operator's name for something agents must not use at the same
	// time. A resource carries no claim logic of its own — its record names
	// the claim kind its claims are taken under, and the fleetkinds provider
	// turns the record into that kind's members. Like commands and apps, no
	// embedded ring.
	KindResource = "resource"
	// KindResourceKind is the user-claim-kind noun (`bashy resource kind
	// add`): a record declaring one coord kind — its match rule, domain,
	// TTL, modes and hook commands — so user kinds work wherever builtin
	// kinds do. Like resources, no embedded ring.
	KindResourceKind = "resourcekind"
	// KindService is the service-unit noun (`bashy service add`): a daemon
	// declaration `bashy supervisord` keeps running. Unlike commands and
	// apps it HAS an embedded ring — the built-in units are compiled-in seeds
	// (docs/bashy-service-design.md).
	KindService = "service"
)

// Tool kind discriminators. The cloudbox Tool registry is shared between
// MCP-style function kits and agentic CLI harnesses; only ToolKindCLI is
// a fleet tool. The others are recognized so they can be skipped by name
// rather than silently mis-parsed.
const (
	ToolKindCLI    = "cli"
	ToolKindFunc   = "func"
	ToolKindWeb    = "web"
	ToolKindSystem = "system"

	// ToolCredentialModelProvider means the harness calls the bound model's
	// provider API directly and therefore needs that provider's credential in
	// its child environment. Subscription-native CLIs such as claude and codex
	// leave this empty because they authenticate through their own login.
	ToolCredentialModelProvider = "model-provider"
)

// Model kind — HOW YOU AUTHENTICATE. Nothing else.
//
// This used to be "the access/billing discriminator" — one field naming two things —
// and it worked only because the two axes happened to travel together in every model we
// had: a seat plan authenticated by an interactive login, an API authenticated by a key
// and billed per token.
//
// z.ai's GLM Coding Plan is the case that separates them: FLAT-RATE BILLING OVER AN API
// KEY. Economically a subscription, operationally a plain HTTP call. There is no value
// of a single enum that can say that.
//
// The tell was already in verify.go, which had to describe BOTH axes in every message
// ("metered api; bills against the vault key", "subscription seat; the CLI
// authenticates interactively"). A field whose every description needs two clauses is
// two fields.
//
// A fourth value (`api-subscription`) would have worked for GLM and then grown as the
// PRODUCT of the axes — a metered vendor CLI needs a fifth, a flat-rate local pool a
// sixth. Same mistake in a new costume. So: Kind is auth, Billing is billing, and each
// names one thing.
const (
	ModelKindSubscription = "subscription" // interactive login; the CLI authenticates on the host
	ModelKindAPI          = "api"          // an API key, named by APIKeyRef
	ModelKindLocal        = "local"        // no credential; pooled local inference via the outpost
)

// Model billing — HOW YOU PAY. Orthogonal to Kind.
//
// Optional. When absent it is DERIVED from Kind by Model.BillingMode(), which reproduces
// the old collapsed behaviour exactly — so every model written before this field existed
// keeps its meaning, and there is no migration.
// The values differ in WHAT HAPPENS WHEN THE QUOTA RUNS OUT, and that is the part that
// matters most — because the two failure modes are opposites:
//
//	flat              -> the agent STOPS WORKING. A reliability event. Loud.
//	flat_then_metered -> the agent KEEPS WORKING AND STARTS CHARGING YOU. A cost event. SILENT.
//
// The second is the dangerous one. An unattended fleet run that exhausts a subscription
// seat does not fail — it quietly moves onto pay-as-you-go and you find out on the
// invoice. That is why it is a first-class value and not a footnote on `flat`.
const (
	BillingMetered = "metered" // per token, always. The next token costs money.
	BillingFlat    = "flat"    // a prepaid seat with a HARD quota. Exhausted -> blocked until it resets.
	BillingFree    = "free"    // your own hardware. No bill at all.

	// BillingFlatThenMetered is a prepaid seat that FALLS BACK TO PER-TOKEN BILLING once
	// the quota is gone, instead of blocking. Anthropic Max/Pro and Codex work this way.
	//
	// At the margin, below quota, it prices exactly like `flat`. The difference is not
	// the price — it is that overrunning does not fail, it BILLS. Routing treats it as
	// flat; `models verify` says the quiet part out loud.
	BillingFlatThenMetered = "flat_then_metered"
)

// Model source — where the row came from, not how it is billed.
const (
	ModelSourceCloud = "cloud"
	ModelSourceLocal = "local"
)

// PromptToken, ModelToken, WorkspaceToken and SessionToken are the
// launch-template placeholders.
const (
	PromptToken    = "{prompt}"
	ModelToken     = "{model}"
	WorkspaceToken = "{workspace}"
	SessionToken   = "{session}" // the current session id, for a context-inheriting fork
	// GOCacheToken is the per-run managed build cache a sandboxed worker must
	// be allowed to write. Only the orchestrator knows it, so it survives
	// rendering as a quoted list element (`,"{gocache}"`) until BindGOCache.
	GOCacheToken = "{gocache}"
)

// BindGOCache fills GOCacheToken in s with cache, or drops the whole list
// element when cache is empty so the result stays well-formed.
func BindGOCache(s, cache string) string {
	elem := `,"` + GOCacheToken + `"`
	if cache == "" {
		return strings.ReplaceAll(s, elem, "")
	}
	return strings.ReplaceAll(s, GOCacheToken, cache)
}

// Tool is an agentic CLI harness.
//
// The canonical YAML keys are `name:` and `kind:`. Assets written before
// that was settled spell them `kit:` and `type:`; both are accepted on
// parse and neither is emitted. See parse.go.
type Tool struct {
	RecordLifecycle `yaml:",inline" schema:"-"`
	Name            string   `yaml:"name" json:"name" doc:"canonical registry name"`
	Kind            string   `yaml:"kind" json:"kind" doc:"tool kind: cli, func, web, or system"` // cli | func | web | system
	Aliases         []string `yaml:"aliases,omitempty" json:"aliases,omitempty" doc:"alternate accepted names"`
	Display         string   `yaml:"display,omitempty" json:"display,omitempty" doc:"human-facing label"`
	// Builtin marks a first-party tool compiled into bashy rather than a
	// droppable seed adapter. Under seeds-off, only builtin tools remain available.
	Builtin bool `yaml:"builtin,omitempty" json:"builtin,omitempty" doc:"first-party tool compiled into bashy"`
	// Hidden keeps a tool in the registry (still detected, still resolvable by
	// explicit name) but omits it from `bashy tool` list/help unless --all.
	Hidden bool    `yaml:"hidden,omitempty" json:"hidden,omitempty" doc:"omit the tool from default listings"`
	CLI    ToolCLI `yaml:"cli,omitempty" json:"cli" doc:"command-line harness settings"`
	Quirks string  `yaml:"quirks,omitempty" json:"quirks,omitempty" doc:"known tool-specific behavior"`

	// Harness scores the capabilities a tool governs regardless of the
	// model behind it (operability, shell, tool-use, isolation). The
	// capability matrix reads these as priors.
	Harness map[string]float64 `yaml:"harness,omitempty" json:"harness,omitempty" doc:"harness capability priors"`

	// Commands exposes this tool's own vendor features (slash commands,
	// skills, subcommands) as named bashy services — the inverse of cligw,
	// which strips them. Data only; see toolcommand.go and
	// docs/tool-commands-design.md (Sprint #324).
	Commands []ToolCommand `yaml:"commands,omitempty" json:"commands,omitempty" doc:"vendor slash commands exposed as bashy tool commands, keyed by canonical cross-tool name"`

	// Integration declares how the tool takes skills, instructions and MCP
	// servers, so bashy can enable its skills in any tool from data
	// (integration.go).
	Integration ToolIntegration `yaml:"integration,omitempty" json:"integration,omitempty" doc:"how the tool takes skills, instruction files and MCP servers"`

	// UsageSignals are the deterministic vendor-message matchers this tool's
	// terminal output and response headers are run through (usage_signals.go).
	UsageSignals []UsageSignal `yaml:"usage_signals,omitempty" json:"usage_signals,omitempty" doc:"deterministic vendor-message matchers (quota errors, rate-limit headers) observed through this tool"`

	Prefs ReaderPrefs `yaml:"prefs,omitempty" json:"prefs,omitzero" doc:"declared reader preferences"`

	Ring assetring.Ring `yaml:"-" json:"ring"`
}

// ValidateAuth checks the tool's subscription-login declaration: every
// ok_match entry must compile as a regex. Called at load like
// ValidateCommands: a bad matcher is reported, never hidden, and the check
// fails closed at runtime.
func (t Tool) ValidateAuth() error {
	for _, m := range t.CLI.Launch.Auth.OkMatch {
		if _, err := regexp.Compile(m); err != nil {
			return fmt.Errorf("fleet: tool %q has invalid auth ok_match %q: %w", t.Name, m, err)
		}
	}
	return nil
}

// Tool command modes.
const (
	ToolCommandPrint = "print" // one-shot through the exec template (or the command's own exec)
	ToolCommandTUI   = "tui"   // typed into a steered interactive session (steer_exec)
	ToolCommandHTTP  = "http"  // a typed JSON HTTP request; no shell or process is involved
)

// ToolCommand is one vendor feature of a tool exposed as a bashy command
// (`<tool>:<name>`). Name is a CANONICAL cross-tool name — every tool
// registers the same feature under the same name (CanonicalToolCommands) —
// and Slash is this tool's own spelling of it.
type ToolCommand struct {
	Name       string            `yaml:"name" json:"name" doc:"canonical cross-tool command name (plan, review, deep-research, ...); unique per tool"`
	Effects    []string          `yaml:"effects,omitempty" json:"effects,omitempty" doc:"declared effect atoms for guarded callers"`
	Confirm    bool              `yaml:"confirm,omitempty" json:"confirm,omitempty" doc:"require explicit operator confirmation (--yes) even without a mutating effect; see NeedsConfirmation"`
	Slash      string            `yaml:"slash" json:"slash" doc:"the tool-specific line to send; {args} is replaced by the caller's text"`
	Mode       string            `yaml:"mode" json:"mode" doc:"print (one-shot via the exec template), tui (steered session), or http (typed JSON request)"`
	Capability string            `yaml:"capability,omitempty" json:"capability,omitempty" doc:"capability tag for --capability routing"`
	Timeout    string            `yaml:"timeout,omitempty" json:"timeout,omitempty" doc:"Go duration bounding the whole command; empty = runner default"`
	Output     string            `yaml:"output,omitempty" json:"output,omitempty" doc:"turn (final message, default), transcript, or file:<glob> (artifacts in the workdir)"`
	Exec       string            `yaml:"exec,omitempty" json:"exec,omitempty" doc:"print only: argv template used instead of cli.launch.exec, for a feature that is a subcommand ({args}, {model}, {workspace})"`
	Steps      []ToolCommandStep `yaml:"steps,omitempty" json:"steps,omitempty" doc:"tui only: scripted frames after the slash line"`
	Quit       string            `yaml:"quit,omitempty" json:"quit,omitempty" doc:"tui only: line that ends the session; empty = the tool's graceful quit"`
	// ExecArgv is a registered vendor record's exec list (Command.Tool), one
	// element per operand; it takes the place of Exec. RecordDigest is that
	// record's Digest. Neither is part of a tool file.
	ExecArgv     []string `yaml:"-" json:"-"`
	RecordDigest string   `yaml:"-" json:"-"`

	HTTP *ToolCommandHTTPAction `yaml:"http,omitempty" json:"http,omitempty" doc:"http only: typed request declaration; JSON is encoded by the runner, never by a shell"`

	Description string         `yaml:"description,omitempty" json:"description,omitempty" doc:"model-facing command description"`
	Args        *CommandSchema `yaml:"args,omitempty" json:"args,omitempty" doc:"typed arguments to a print command"`
	Unit        string         `yaml:"unit,omitempty" json:"unit,omitempty" doc:"offer output unit: call (default), seconds or bytes"`
}

// ToolCommandHTTPAction is the declarative transport for a tool command that talks
// directly to a local service. Body is encoded with encoding/json. String
// values may contain {args}, which is replaced verbatim by the caller's text
// before encoding; it is never parsed or evaluated as JSON or shell source.
//
// Args, when declared, replaces {args} with typed binding: each caller word is
// bound to one declared argument (positionally, or by --name / --name=value)
// and set as its own JSON value at the argument's body field. A declaration
// with args may not also use {args}, and a caller word that binds to nothing
// is an error raised before any request is made.
//
// URL is an absolute base URL and Path is an optional endpoint path. A URL may
// instead include its endpoint path directly. TokenFile reads a local secret
// file; TokenRef resolves one credential through the host secret bindings.
type ToolCommandHTTPAction struct {
	Method    string               `yaml:"method" json:"method" doc:"HTTP method (GET, POST, PUT, PATCH or DELETE)"`
	URL       string               `yaml:"url" json:"url" doc:"absolute HTTP base URL; loopback only unless effects include net and remote"`
	Path      string               `yaml:"path,omitempty" json:"path,omitempty" doc:"optional endpoint path appended to url"`
	Body      map[string]any       `yaml:"body,omitempty" json:"body,omitempty" doc:"JSON object encoded by encoding/json; string values may use {args}"`
	TokenFile string               `yaml:"token_file,omitempty" json:"token_file,omitempty" doc:"owner-managed file containing the bearer token"`
	TokenRef  string               `yaml:"token_ref,omitempty" json:"token_ref,omitempty" doc:"secret credential ref resolved through the host secrets map"`
	Args      []ToolCommandHTTPArg `yaml:"args,omitempty" json:"args,omitempty" doc:"typed caller arguments bound into the JSON body, in positional order"`
}

// ToolCommandHTTPArg binds one caller argument into an HTTP command's JSON
// body. Values are typed by the runner and set with encoding/json; nothing
// is interpolated into a string or evaluated.
type ToolCommandHTTPArg struct {
	Name     string         `yaml:"name" json:"name" doc:"argument name; also accepted as --name VALUE or --name=VALUE"`
	Field    string         `yaml:"field,omitempty" json:"field,omitempty" doc:"dotted JSON body path the value is set at; empty = name"`
	Type     string         `yaml:"type,omitempty" json:"type,omitempty" doc:"string (default), integer or boolean; ignored when enum is set"`
	Required bool           `yaml:"required,omitempty" json:"required,omitempty" doc:"the caller must supply a value"`
	Default  string         `yaml:"default,omitempty" json:"default,omitempty" doc:"value used when the caller omits an optional argument; bound like caller input"`
	Enum     map[string]any `yaml:"enum,omitempty" json:"enum,omitempty" doc:"closed projection: caller value -> JSON value sent; any other value is refused"`
	MaxLen   int            `yaml:"max_len,omitempty" json:"max_len,omitempty" doc:"maximum caller value length in bytes; 0 = 4096"`
}

// Typed HTTP argument kinds.
const (
	ToolCommandArgString   = "string"
	ToolCommandArgInteger  = "integer"
	ToolCommandArgBoolean  = "boolean"
	ToolCommandArgJSONFile = "json-file"
)

// ToolCommandArgMaxLen bounds a caller value whose declaration sets no max_len.
const ToolCommandArgMaxLen = 4096

// BodyField is the dotted body path the argument is set at.
func (a ToolCommandHTTPArg) BodyField() string {
	if a.Field != "" {
		return a.Field
	}
	return a.Name
}

// ToolCommandStep is one scripted TUI frame. Exactly one field is set.
type ToolCommandStep struct {
	Say      string `yaml:"say,omitempty" json:"say,omitempty" doc:"type a line into the session"`
	Key      string `yaml:"key,omitempty" json:"key,omitempty" doc:"send one named key verbatim (esc, enter, tab, ctrl-c, ...)"`
	WaitIdle string `yaml:"wait_idle,omitempty" json:"wait_idle,omitempty" doc:"wait until the session is quiet for this Go duration"`
}

type ToolCLI struct {
	Binary   string        `yaml:"binary,omitempty" json:"binary,omitempty" doc:"executable to run"`
	Versions []ToolVersion `yaml:"versions,omitempty" json:"versions,omitempty" doc:"known downloadable versions"`
	// Managed pins a binmgr-managed install of the vendor's published artifact
	// (version + per-platform digest). When present it is the ONLY binary a
	// launch uses; see managed.go for the override and self-update rules.
	Managed *ToolManaged `yaml:"managed,omitempty" json:"managed,omitempty" doc:"pinned binmgr-managed install: vendor artifact per platform, verified by digest"`
	Linux   ToolLinux    `yaml:"linux,omitempty" json:"linux,omitempty" doc:"Linux image installation recipe, separate from host installation"`
	Launch  ToolLaunch   `yaml:"launch,omitempty" json:"launch" doc:"headless and interactive launch contract"`
}

// ToolLinux describes how a CLI is installed in a sealed Linux image.
// It is intentionally separate from ToolVersion.Install, which is a host
// installation recipe.
type ToolLinux struct {
	Install  string   `yaml:"install,omitempty" json:"install,omitempty" doc:"shell command run in the Linux image; {version} is replaced by cli.versions.version"`
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty" doc:"apt packages required before installation"`
	Binary   string   `yaml:"binary,omitempty" json:"binary,omitempty" doc:"binary path or name in the Linux image"`
}

type ToolVersion struct {
	Version  string `yaml:"version,omitempty" json:"version,omitempty" doc:"version identifier"`
	Download string `yaml:"download,omitempty" json:"download,omitempty" doc:"download location"`
	Install  string `yaml:"install,omitempty" json:"install,omitempty" doc:"installation command"`
}

// ToolLaunch is how the orchestrator invokes a tool headlessly.
type ToolLaunch struct {
	Decoder            ToolDecoder      `yaml:"decoder,omitempty" json:"decoder,omitempty" doc:"stdout event text selection"`
	StdinFormat        string           `yaml:"stdin_format,omitempty" json:"stdin_format,omitempty" doc:"stdin JSON user message shape"`
	GatewayArgs        []GatewayArgStep `yaml:"gateway_args,omitempty" json:"gateway_args,omitempty" doc:"ordered gateway argv edits"`
	EffortArgs         []string         `yaml:"effort_args,omitempty" json:"effort_args,omitempty" doc:"argv template for declared reasoning effort"`
	NativeSystemPrompt bool             `yaml:"native_system_prompt,omitempty" json:"native_system_prompt,omitempty" doc:"gateway supplies system instructions natively"`
	InstructionsFile   bool             `yaml:"instructions_file,omitempty" json:"instructions_file,omitempty" doc:"gateway writes instructions and optional model catalog"`
	// Exec is the argv template. {prompt} is replaced by the task text and
	// {model} by the bound model's upstream id. When no model is bound,
	// {model} and the flag token immediately preceding it are dropped, so
	// a template with a model flag degrades exactly to one without.
	Exec string `yaml:"exec,omitempty" json:"exec,omitempty" doc:"headless argv template"`
	// Warm declares how cligw may start a one-shot process before its prompt is
	// known. Empty and "cold" both defer process creation until the request.
	// stdin-stream-json sends one tool-specific JSON user message, stdin sends
	// the prompt bytes directly, and acp is reserved for the ACP transport.
	Warm string `yaml:"warm,omitempty" json:"warm,omitempty" doc:"prewarm transport: stdin-stream-json, acp, stdin, or cold"`
	// Credential declares how this harness authenticates a bound model.
	// "model-provider" grants only the credential named by Model.APIKeyRef, or
	// by Model.Provider when no explicit key reference exists. Values remain in
	// the launcher environment; this field carries names and policy only.
	Credential string `yaml:"credential,omitempty" json:"credential,omitempty" doc:"credential policy for bound models"`
	// CredentialEnv maps a model api_key_ref to the environment variable this
	// CLI expects. The launcher finds the value under the ordinary names for the
	// reference, then projects it under this declared name after scrubbing the
	// child environment. This keeps provider-specific spelling in fleet assets.
	CredentialEnv map[string]string `yaml:"credential_env,omitempty" json:"credential_env,omitempty" doc:"api_key_ref to CLI credential environment variable aliases"`
	// KeyEnv names the environment variables that receive the bound model's
	// credential whatever its api_key_ref — the protocol's key name (an
	// OpenAI-compatible CLI reads OPENAI_API_KEY for every endpoint). A
	// CredentialEnv entry for the ref still wins. names only; the child
	// firewall copies the value after scrubbing.
	KeyEnv []string `yaml:"key_env,omitempty" json:"key_env,omitempty" doc:"environment variables that receive the bound model's credential"`
	// Env is KEY=VALUE pairs set on every launch. Values may carry the bound
	// model's {model} (its tool-specific id), {base_url}, {base_url_origin}
	// (scheme://host[:port]), {base_url_path} and {state_dir} (a bashy-owned
	// directory private to the tool:model binding); a pair whose placeholder has
	// no value for this launch is dropped, never set empty. A tool that takes
	// its model from the environment declares {model} here instead of argv.
	Env []string `yaml:"env,omitempty" json:"env,omitempty" doc:"KEY=VALUE pairs set on every launch ({model}, {base_url}, {base_url_origin}, {base_url_path}, {state_dir})"`
	// Setup is a Bash# snippet (classic shell is valid Bash#) bashy runs
	// immediately before every launch of
	// this tool (headless, steered, ACP, weave, cligw alike), in the tool's own
	// child environment and working directory: write the provider config the
	// CLI reads, select its default model. Placeholders are the Env ones,
	// shell-quoted; credentials are referenced as $VARS from KeyEnv or
	// CredentialEnv, never as placeholders. A failing setup fails the launch.
	Setup string `yaml:"setup,omitempty" json:"setup,omitempty" doc:"shell snippet run before every launch ({model}, {base_url}, ... shell-quoted)"`
	// MinContext is the smallest context window (tokens) this CLI accepts;
	// a binding to a model whose declared context_length is below it is
	// refused at launch with a clear message instead of failing inside the
	// tool. 0 means no minimum. A model with no declared length is not
	// checked: the tool's own error remains the authority there.
	MinContext int64 `yaml:"min_context,omitempty" json:"min_context,omitempty" doc:"smallest model context window (tokens) the CLI accepts"`
	// WorkspaceArg is an optional argv fragment that binds the launched tool to
	// the orchestrator's allocated workspace. {workspace} is replaced by that
	// absolute path. It is rendered immediately after the binary, before the
	// exec template's model and prompt arguments. Tools that do not declare it
	// retain their existing argv exactly.
	WorkspaceArg string `yaml:"workspace_arg,omitempty" json:"workspace_arg,omitempty" doc:"argv fragment binding a workspace"`
	// WorkspacePreflightExec is an optional read-only launch template used to
	// ask the tool which PWD/project directory it selected. The launcher supplies
	// a reporting prompt and refuses to start the source-writing invocation
	// unless the reported path equals the allocated workspace.
	WorkspacePreflightExec string `yaml:"workspace_preflight_exec,omitempty" json:"workspace_preflight_exec,omitempty" doc:"read-only workspace verification template"`
	// VersionProbeExec is an optional provider-declared, read-only command used
	// by fleet capability probing instead of assuming every CLI accepts --version.
	VersionProbeExec string `yaml:"version_probe_exec,omitempty" json:"version_probe_exec,omitempty" doc:"version-probe argv template"`
	// PromptPosition records where the prompt goes for consumers that
	// cannot read the template (cloudbox conductor). Advisory here: the
	// {prompt} placeholder is authoritative.
	PromptPosition string `yaml:"prompt_position,omitempty" json:"prompt_position,omitempty" doc:"declared prompt position"`
	// TrustPreseed names a config file the host must pre-seed so the CLI
	// does not no-op on a first-run trust prompt.
	TrustPreseed string       `yaml:"trust_preseed,omitempty" json:"trust_preseed,omitempty" doc:"config path preseeded for workspace trust"`
	Watchdog     ToolWatchdog `yaml:"watchdog,omitempty" json:"watchdog" doc:"runtime resource limits"`

	// SupportsSay marks a tool that CAN be steered mid-run — a capability fact
	// about the tool, MEASURED (pkg/agentpty/steer_live_test.go), not asserted.
	SupportsSay bool `yaml:"supports_say,omitempty" json:"supports_say,omitempty" doc:"whether live steering is supported"`

	// SteerInterrupt marks a tool whose TUI will not take a typed line until its
	// current turn ends, so `bashy chat steer` sends ESC before the line. Only for
	// a CLI that needs it: a TUI that merely drops a busy-time Enter is covered by
	// agentpty's second Enter (Muse Code 1.3 turned out to be that case).
	SteerInterrupt bool `yaml:"steer_interrupt,omitempty" json:"steer_interrupt,omitempty" doc:"interrupt (ESC) before a steer line"`

	// ACPExec is the argv template that launches this tool as an ACP AGENT
	// speaking JSON-RPC on stdio. Empty means the tool does not speak ACP and
	// the launcher falls to the next rung.
	//
	// NO {prompt}: the prompt travels in the ACP session rather than argv,
	// which is what gives the transport a real turn boundary. {model} is only
	// for a tool that takes its model at start (ycode); it goes away with its
	// flag when no model is bound. Otherwise the model is chosen in the session
	// (ACPSessionModel), or a bound model refuses the ACP rung.
	ACPExec string `yaml:"acp_exec,omitempty" json:"acp_exec,omitempty" doc:"ACP agent argv template"`

	// ACPSessionModel says that the tool offers its models as a session option
	// (category "model"), so bashy can select the bound one after opening the
	// session. MEASURED, not assumed: without it a bound model refuses ACP.
	ACPSessionModel bool `yaml:"acp_session_model,omitempty" json:"acp_session_model,omitempty" doc:"the ACP session lets the client choose the model"`

	// ACPReadOnly is the session mode that keeps a read-only session from
	// writing (claude: plan, codex: read-only). It is for a tool that acts
	// without asking; one that asks is refused by bashy's own answer.
	// ACPReadOnlyNone: no mode of this tool does it, so a read-only session
	// takes the tool's ordinary launch.
	ACPReadOnly string `yaml:"acp_read_only,omitempty" json:"acp_read_only,omitempty" doc:"ACP session mode selected for a read-only session; none: it has no such mode, use the ordinary launch"`

	// ACPDefault puts the tool's live sessions on ACP without BASHY_ACP. Set it
	// only after the tool passed the proof in docs/agent-cli-adapters.md.
	ACPDefault bool `yaml:"acp_default,omitempty" json:"acp_default,omitempty" doc:"drive live sessions over ACP by default"`

	// ACPTurns is for a tool that does not speak ACP but can go on with a
	// session from its command line. acp_exec is then the command for ONE turn,
	// and bashy's own ACP server (`bashy acp --turns`) runs it for each prompt.
	ACPTurns *ToolACPTurns `yaml:"acp_turns,omitempty" json:"acp_turns,omitempty" doc:"acp_exec runs one turn; bashy serves ACP around it"`

	// ACPAdapter pins the process acp_exec runs when the tool needs a bridge
	// to speak ACP (or the release that speaks it natively): registry id,
	// npm release, tarball digest. See acpadapter.go.
	ACPAdapter *ToolACPAdapter `yaml:"acp_adapter,omitempty" json:"acp_adapter,omitempty" doc:"pinned ACP adapter release behind acp_exec"`

	// EventsArg is how this tool is told to stream STRUCTURED EVENTS, if it can.
	//
	// This is the difference between a first-party harness and a third-party one,
	// and it is not cosmetic. Without it, bashy decides a turn has ended by
	// WATCHING FOR SILENCE — 25 seconds of no output (see chat.Session.WaitIdle).
	// That heuristic is wrong in both directions: an agent that pauses to think
	// looks finished, and an agent that renders a spinner never does. Every turn
	// also pays the 25 seconds on its way out, which is why `meet --steerable` is
	// a flag and not the default.
	//
	// A tool that declares this gets a real boundary instead: it says `turn.end`,
	// and bashy believes it, because it is a fact the agent reported rather than a
	// silence bashy interpreted.
	//
	// Template with one token: {path}. e.g. `--events {path}`.
	// The events are NDJSON, one object per line, with at minimum:
	//     {"type":"turn.start"} {"type":"tool.call"} {"type":"turn.end", ...}
	EventsArg string `yaml:"events_arg,omitempty" json:"events_arg,omitempty" doc:"structured-event side-channel argument"`

	// EventsStdout is the same capability for tools that stream on STDOUT
	// rather than into a file bashy names.
	//
	// EventsArg above was written for ycode, which takes a path and writes
	// NDJSON there. Every third-party tool measured on the wire does the
	// opposite — claude, codex and agy each stream to stdout and accept no path
	// at all — so declaring EventsArg for them would render a flag that does not
	// exist. Two fields, because they are two different plumbing paths: one
	// opens a side channel, the other means stdout is no longer a transcript to
	// scrape but a stream to parse.
	//
	// Fixed argv, no {path} token. Measured 2026-07-31:
	//
	//	claude   -p {prompt} --output-format stream-json --verbose
	//	codex    exec --json
	//	agy      -p {prompt} --output-format stream-json
	//
	// THESE ARE PRINT-MODE FLAGS, AND THAT BOUNDS WHAT THEY BUY. All three
	// belong to the one-shot Exec path (`-p`, `exec`) — claude states outright
	// that stream-json works only with --print — and none is available on
	// SteerExec, the bare interactive TUI.
	//
	// So they do NOT remove the 25-second silence tax, and it would be wrong to
	// wire them expecting that. The tax lives on the STEERING path (coach,
	// foreman, meet, herald all call Session.WaitIdle), where a session persists
	// across turns and these flags cannot be passed. A one-shot already has an
	// exact boundary: the process exits.
	//
	// What they buy instead is the fleet-evidence property — a tool call, a
	// stop_reason and an error status as STRUCTURED FACTS rather than lines
	// scraped back out of a terminal and guessed at. That is worth having, and
	// it is a different thing from turn detection.
	EventsStdout string `yaml:"events_stdout,omitempty" json:"events_stdout,omitempty" doc:"structured-event stdout arguments"`

	// EventsDone declares how THIS tool spells "the turn ended".
	//
	// The EventsArg contract documented `{"type":"turn.end"}` and no third-party
	// tool says that. Measured on the wire, the same fact has three spellings —
	// codex `type: turn.completed`, claude `type: result`, agy `event: result` —
	// and even the KEY differs, so a matcher that assumed `type` would silently
	// never fire on agy. Silently, because a boundary that never arrives is
	// indistinguishable from a tool that is still thinking: the reader would
	// fall back to the 25-second silence tax it was trying to escape, and
	// nothing would report that the declaration was wrong.
	//
	// Declared per tool rather than inferred, for the reason this package
	// declares everything else: a guess that happens to work is a guess that
	// breaks on the next release with nobody watching.
	EventsDone EventsDone `yaml:"events_done,omitempty" json:"events_done,omitempty" doc:"terminal-event matcher"`

	// EventsOutcome locates the VERDICT inside that terminal event.
	//
	// The exit code is not it. "All three harnesses EXITED 0 WHEN THEY FAILED"
	// is recorded in the umbrella's own notes, so a caller reading the status
	// learns nothing and reports success. The stream carries what the exit does
	// not. See eventsoutcome.go for why only SUCCESS is declarable.
	EventsOutcome EventsOutcome `yaml:"events_outcome,omitempty" json:"events_outcome,omitempty" doc:"terminal-event success rule"`

	// EventsFail names the event kinds that mean the turn FAILED, so a launcher
	// can turn a tool's "exit 0 with an error event" into a non-zero exit.
	// Declared only from a MEASURED failure line (see eventsfail.go).
	EventsFail EventsDone `yaml:"events_fail,omitempty" json:"events_fail,omitempty" doc:"event kinds that mean the turn failed, whatever the exit code"`

	// SteerExec is the argv template that ACTUALLY accepts steering, and it is
	// usually NOT Exec.
	//
	// A headless one-shot has nothing to steer: `codex exec` and `agy -p` run the
	// prompt and exit. Steering needs the tool's interactive session — bare `codex`,
	// or `agy -i` ("run an initial prompt interactively and CONTINUE the session").
	//
	// Two templates, because the choice is a real trade. Exec gives a clean captured
	// answer (stdout and stderr stay apart on a pipe). SteerExec gives a session you
	// can interrupt, at the cost of a pty that merges the tool's chrome into the
	// transcript. A launcher picks by what it needs; the registry refuses to pretend
	// one launch does both.
	SteerExec string `yaml:"steer_exec,omitempty" json:"steer_exec,omitempty" doc:"interactive steerable argv template"`

	// ForkExec is the argv template that FORKS the tool's current session — a new,
	// independent session that inherits the live transcript — instead of starting
	// fresh. {session} = the current session id, {prompt} = the directive, {model}
	// = the model. This is what makes `delegate self` a true context-inheriting
	// fork ("delegate to yourself, no re-briefing"). ONLY a tool with a genuine
	// HEADLESS, NON-mutating fork declares this: claude has one
	// (`--resume <id> --fork-session -p`), codex does NOT — its headless `resume`
	// APPENDS to the parent thread, which would corrupt the steward's own session,
	// so codex has no ForkExec and `delegate self` falls back to a fresh instance.
	ForkExec string `yaml:"fork_exec,omitempty" json:"fork_exec,omitempty" doc:"context-inheriting fork argv template"`
	// SessionEnv names the env var(s) that carry this tool's current session id
	// when it drives a subprocess (e.g. CLAUDE_CODE_SESSION_ID). First non-empty
	// wins. Without a readable session id, a ForkExec that needs {session} cannot
	// fire, and delegate self falls back to a fresh instance.
	SessionEnv []string `yaml:"session_env,omitempty" json:"session_env,omitempty" doc:"environment variables carrying the session id"`

	// SupportsGracefulQuit marks a tool that exits cleanly on a quit signal.
	SupportsGracefulQuit bool `yaml:"supports_graceful_quit,omitempty" json:"supports_graceful_quit,omitempty" doc:"whether a quit signal exits cleanly"`
	// TrustClear is the steering input that clears a trust prompt.
	TrustClear string `yaml:"trust_clear,omitempty" json:"trust_clear,omitempty" doc:"input that clears a trust prompt"`
	// AuthHint explains an interactive sign-in the tool needs before it
	// can run headless at all.
	AuthHint string `yaml:"auth_hint,omitempty" json:"auth_hint,omitempty" doc:"interactive authentication guidance"`
	// Auth declares the vendor subscription-login check (Sprint 584 adapter
	// contract, Sprint 646 decisions 4-5). It replaces the per-tool Go tables
	// that used to live in chat/delegate_guard.go: the check argv, the
	// success matchers, and the subscription-lane argv pinning.
	Auth ToolAuth `yaml:"auth,omitempty" json:"auth,omitempty" doc:"subscription-login check: check_exec argv, ok_match regexes, lane_args pinning"`
	// ConfigDirEnv names the environment variable that carries this tool's
	// per-worker config directory (Sprint 584 adapter contract). It replaces
	// the derived TOOLNAME_CONFIG_DIR cases in weave/booth.go: the declared
	// name wins, and tools without one keep the derived fallback. A vendor
	// CLI that relocates through its own variable (CLAUDE_CONFIG_DIR,
	// CODEX_HOME) names it here; otherwise the name is a bashy-internal
	// redirect the booth sets alongside its HOME/XDG relocation.
	ConfigDirEnv string `yaml:"config_dir_env,omitempty" json:"config_dir_env,omitempty" doc:"environment variable carrying the per-worker config directory"`
	// Notes is the free-text launch contract commentary.
	Notes string `yaml:"notes,omitempty" json:"notes,omitempty" doc:"launch contract notes"`
	// EnvMarkers are environment variables whose presence identifies this
	// tool as the one currently running.
	EnvMarkers []string `yaml:"env_markers,omitempty" json:"env_markers,omitempty" doc:"environment variables identifying the tool"`
	// Unsafe declares this tool's own kill-switch spelling (agent-cli-adapters
	// design): Canonical is the single flag kept when a template carries
	// several spellings, Values adds value-qualified unsafe flags (flag ->
	// values) to the core's guard. Declarations only ever ADD to what the core
	// refuses; they can never make a flag safe.
	Unsafe ToolUnsafe `yaml:"unsafe,omitempty" json:"unsafe,omitzero" doc:"tool kill-switch spelling: canonical flag and value-qualified unsafe flags"`
}

// GatewayArgStep applies one declared edit to the gateway's launch argv.
type GatewayArgStep struct {
	Action string   `yaml:"action" json:"action" doc:"argv edit operation"`
	Args   []string `yaml:"args,omitempty" json:"args,omitempty" doc:"argv tokens or placeholders for this edit"`
	When   string   `yaml:"when,omitempty" json:"when,omitempty" doc:"condition for applying this edit"`
}

// ToolAuth is a vendor CLI's subscription-login contract, read from the tool
// asset instead of a Go switch (Sprint 584 adapter contract, Sprint 646
// decisions 4-5). The check runs the tool binary with CheckExec argv in the
// scrubbed delegate environment; the lane args pin the subscription login
// lane on the probe and on the task. No API-key fallback exists: a tool that
// declares no check fails closed, and a check that finds no subscription
// login refuses the launch.
type ToolAuth struct {
	// CheckExec is the argv fragment after the binary (whitespace-separated,
	// like an exec template): "auth status --json" for claude,
	// "login status" for codex.
	CheckExec string `yaml:"check_exec,omitempty" json:"check_exec,omitempty" doc:"argv after the binary that reports subscription login state"`
	// OkMatch lists regexes that must ALL match the check's combined
	// stdout/stderr (plus exit 0) for the login to count as verified.
	// Empty means the exit code alone decides. Multiple entries are
	// order-independent: claude's JSON status needs loggedIn AND the
	// oauth_token method, in whatever order the CLI prints them.
	OkMatch []string `yaml:"ok_match,omitempty" json:"ok_match,omitempty" doc:"regexes that must all match the check output for a verified login"`
	// LaneArgs pins the subscription lane: appended before the check argv
	// on the probe and before the prompt on the task. Empty when the
	// vendor documents no equivalent switch.
	LaneArgs []string `yaml:"lane_args,omitempty" json:"lane_args,omitempty" doc:"argv pinning the subscription login lane on probe and task"`
	// TokenRef names the vault credential projected into the worker
	// environment for tools whose documented headless method is a
	// long-lived OAuth token (claude setup-token). The ref resolves
	// through secrets.ResolveAgentKey (host secrets.map binding, then the
	// vault) and lands via secrets.PreserveEnvNames; an unresolvable ref
	// refuses the launch, never falls back to an API key. Empty when the
	// credential lives in the worker config dir instead (codex device-code
	// cache, agy persisted sign-in, muse subscription credential).
	TokenRef string `yaml:"token_ref,omitempty" json:"token_ref,omitempty" doc:"vault credential ref projected as the worker subscription token"`
	// LoginSession lists the operating systems (GOOS values) on which the
	// tool's subscription login lives in the user's login session (the
	// macOS keychain), so a process outside that session, such as a boot
	// service, cannot use it. The model door forwards such a tool to the
	// user's session door (`bashy llm up --session`). Measured per OS.
	LoginSession []string `yaml:"login_session,omitempty" json:"login_session,omitempty" doc:"GOOS values where the tool login needs the user login session (keychain)"`
	// SignInExec is the argv fragment after the binary that opens the vendor's
	// own browser sign-in and needs no terminal ("auth login" for claude).
	SignInExec string `yaml:"sign_in_exec,omitempty" json:"sign_in_exec,omitempty" doc:"argv after the binary that opens the vendor's browser sign-in"`
}

// NeedsLoginSession reports whether the tool's login needs the user's login
// session on goos.
func (a ToolAuth) NeedsLoginSession(goos string) bool {
	for _, g := range a.LoginSession {
		if g == goos {
			return true
		}
	}
	return false
}

// ToolDecoder selects answer text from a structured stdout event.
type ToolDecoder struct {
	Kind      string `yaml:"kind,omitempty" json:"kind,omitempty" doc:"event envelope kind and text filter"`
	TextPath  string `yaml:"text_path,omitempty" json:"text_path,omitempty" doc:"dotted path to answer text"`
	FinalPath string `yaml:"final_path,omitempty" json:"final_path,omitempty" doc:"dotted path to terminal answer snapshot"`
}

type ToolWatchdog struct {
	MaxRuntime string `yaml:"max_runtime,omitempty" json:"max_runtime,omitempty" doc:"maximum run duration"`
	MemLimit   string `yaml:"mem_limit,omitempty" json:"mem_limit,omitempty" doc:"maximum memory use"`
}

// IsCLI reports whether this tool is an agentic CLI — the only tool kind
// the fleet drives. A missing kind means an old asset that predates the
// discriminator; those were all function kits, so absence is not cli.
func (t Tool) IsCLI() bool { return t.Kind == ToolKindCLI }

// Argv renders the launch template. modelID is the bound model's upstream
// id ("" when the tool must choose its own model); prompt is the task
// text. When modelID is empty, {model} and any flag token immediately
// before it are dropped.
//
// Tokens are whitespace-separated: launch templates are flag lists, never
// shell. A template that needs quoting is a template in the wrong place.
func (t Tool) Argv(modelID, prompt string) []string {
	return t.ArgvWithWorkspace("", modelID, prompt)
}

// ArgvWithWorkspace renders the headless launch and, when the tool declares a
// workspace binding, inserts it directly after the binary. Passing an empty
// workspace preserves the historical template rendering.
func (t Tool) ArgvWithWorkspace(workspace, modelID, prompt string) []string {
	return t.renderLaunch(t.CLI.Launch.Exec, workspace, modelID, "", prompt)
}

func (t Tool) renderLaunch(tmpl, workspace, modelID, session, prompt string) []string {
	fields := strings.Fields(tmpl)
	out := make([]string, 0, len(fields)+1)
	for i, f := range fields {
		if i == 1 && workspace != "" {
			for _, wf := range strings.Fields(t.CLI.Launch.WorkspaceArg) {
				wf = strings.ReplaceAll(wf, WorkspaceToken, workspace)
				if workspace != WorkspaceToken {
					wf = BindGOCache(wf, "")
				}
				out = append(out, wf)
			}
		}
		switch f {
		case ModelToken:
			if modelID != "" {
				out = append(out, modelID)
			} else if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") {
				out = out[:n-1] // drop the orphaned flag
			}
		case PromptToken:
			out = append(out, prompt)
		case SessionToken:
			out = append(out, session)
		case WorkspaceToken:
			out = append(out, workspace)
		default:
			// A token carrying {model} inside it (provider/{model}) renders
			// the model in place; unbound, it goes the way a bare {model}
			// does, taking its orphaned flag with it.
			if strings.Contains(f, ModelToken) {
				if modelID == "" {
					if n := len(out); n > 0 && strings.HasPrefix(out[n-1], "-") {
						out = out[:n-1]
					}
					continue
				}
				f = strings.ReplaceAll(f, ModelToken, modelID)
			}
			out = append(out, strings.ReplaceAll(f, WorkspaceToken, workspace))
		}
	}
	return out
}

// WorkspacePreflightArgv renders the tool-declared, read-only workspace
// reporting command. It reports false when no command is declared.
func (t Tool) WorkspacePreflightArgv(workspace, modelID, prompt string) ([]string, bool) {
	if strings.TrimSpace(t.CLI.Launch.WorkspacePreflightExec) == "" {
		return nil, false
	}
	return t.renderLaunch(t.CLI.Launch.WorkspacePreflightExec, workspace, modelID, "", prompt), true
}

// VersionProbeArgv renders the provider-declared capability probe. Tools with
// no declaration retain the universal --version convention.
func (t Tool) VersionProbeArgv() []string {
	if strings.TrimSpace(t.CLI.Launch.VersionProbeExec) == "" {
		return []string{t.CLI.Binary, "--version"}
	}
	return t.renderLaunch(t.CLI.Launch.VersionProbeExec, "", "", "", "")
}

// TakesModel reports whether the launch template can select a model. A
// tool without a {model} placeholder cannot: binding it to a model is a
// label, not a selection.
func (t Tool) TakesModel() bool {
	if strings.Contains(t.CLI.Launch.Exec, ModelToken) {
		return true
	}
	for _, kv := range t.CLI.Launch.Env {
		if strings.Contains(kv, ModelToken) {
			return true
		}
	}
	return strings.Contains(t.CLI.Launch.Setup, ModelToken)
}

// ModelViaLaunch reports whether the tool receives its bound model through
// the launch environment or the setup hook rather than its argv. Such a tool
// can carry a binding over ACP, whose launch has no model flag.
func (t Tool) ModelViaLaunch() bool {
	if strings.Contains(t.CLI.Launch.Setup, ModelToken) {
		return true
	}
	for _, kv := range t.CLI.Launch.Env {
		if strings.Contains(kv, ModelToken) {
			return true
		}
	}
	return false
}

// SetupScript renders the tool's setup snippet for one launch, every
// placeholder value single-quoted for the shell ("" when the tool declares
// no setup).
func (t Tool) SetupScript(v LaunchVars) string {
	s := strings.TrimSpace(t.CLI.Launch.Setup)
	if s == "" {
		return ""
	}
	var pairs []string
	for tok, val := range v.tokens() {
		pairs = append(pairs, tok, shellQuote(val))
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// UsesStateDir reports whether the launch argv, env or setup refers to {state_dir}.
func (t Tool) UsesStateDir() bool {
	if strings.Contains(t.CLI.Launch.Exec, StateDirToken) {
		return true
	}
	if strings.Contains(t.CLI.Launch.Setup, StateDirToken) {
		return true
	}
	for _, kv := range t.CLI.Launch.Env {
		if strings.Contains(kv, StateDirToken) {
			return true
		}
	}
	return false
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Launch-env placeholders filled from the bound model's endpoint, plus the
// bashy-owned private directory a tool's setup writes its config into.
const (
	BaseURLToken       = "{base_url}"
	BaseURLOriginToken = "{base_url_origin}"
	BaseURLPathToken   = "{base_url_path}"
	StateDirToken      = "{state_dir}"
)

// LaunchVars are the per-launch values the env and setup placeholders take.
// StateDir is a bashy-owned directory private to one tool:model binding, so a
// setup never rewrites the user's own configuration of the same CLI.
type LaunchVars struct {
	Model    string // the tool-specific model id
	BaseURL  string // the bound model's endpoint
	StateDir string // bashy-owned per-binding config dir
}

func (v LaunchVars) tokens() map[string]string {
	origin, path := splitBaseURL(v.BaseURL)
	return map[string]string{
		ModelToken:         v.Model,
		BaseURLToken:       v.BaseURL,
		BaseURLOriginToken: origin,
		BaseURLPathToken:   path,
		StateDirToken:      v.StateDir,
	}
}

// LaunchEnv renders the tool's launch env for one launch (empty LaunchVars
// fields mean no model is bound, or it has no endpoint). A pair whose placeholder has no
// value is dropped rather than set empty, so a tool's own default survives.
func (t Tool) LaunchEnv(v LaunchVars) []string {
	if len(t.CLI.Launch.Env) == 0 {
		return nil
	}
	vals := v.tokens()
	var out []string
	for _, kv := range t.CLI.Launch.Env {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(key) == "" {
			continue
		}
		drop := false
		for tok, v := range vals {
			if strings.Contains(val, tok) {
				if v == "" {
					drop = true
					break
				}
				val = strings.ReplaceAll(val, tok, v)
			}
		}
		if !drop {
			out = append(out, key+"="+val)
		}
	}
	return out
}

// splitBaseURL splits an endpoint into scheme://host[:port] and its path
// ("/api/coding/paas/v4"); both are "" when baseURL is not an absolute URL.
func splitBaseURL(baseURL string) (origin, path string) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(baseURL), "://")
	if !ok || scheme == "" || rest == "" {
		return "", ""
	}
	host, p, _ := strings.Cut(rest, "/")
	if host == "" {
		return "", ""
	}
	if p != "" {
		path = "/" + strings.TrimRight(p, "/")
	}
	return scheme + "://" + host, path
}

// CredentialRefFor returns the single credential reference this tool needs to
// invoke m. An explicit model key always wins. A direct-provider harness may
// derive the conventional key name from the provider; subscription-native
// tools receive nothing.
func (t Tool) CredentialRefFor(m Model) string {
	if strings.TrimSpace(m.APIKeyRef) != "" {
		return m.APIKeyRef
	}
	if t.CLI.Launch.Credential == ToolCredentialModelProvider {
		return m.Provider
	}
	return ""
}

// ModelFlag is the flag token that carries the model — the token immediately
// before {model} in the launch template, when it is a flag.
//
// A caller that already holds an argv from somewhere else (a self-healed tool
// profile, say) needs the flag's spelling to add the model to it. It returns
// "" when the template positions the model without a flag, and such a template
// can only be rendered whole, by Argv.
func (t Tool) ModelFlag() string {
	fields := strings.Fields(t.CLI.Launch.Exec)
	for i, f := range fields {
		if f == ModelToken && i > 0 && strings.HasPrefix(fields[i-1], "-") {
			return fields[i-1]
		}
	}
	return ""
}

// Binary is the executable to run: the declared one, else the tool's name.
func (t Tool) Binary() string {
	if t.CLI.Binary != "" {
		return t.CLI.Binary
	}
	return t.Name
}

// IsPinned reports whether the tool's binary is set to a path rather than a bare name.
func (t Tool) IsPinned() bool {
	return IsPathLike(strings.TrimSpace(t.CLI.Binary))
}

// MissingHelpers reports any known helper executables that are missing from a
// pinned tool's directory, along with a recommended fix command.
func (t Tool) MissingHelpers() ([]string, string) {
	if f := extensions.ToolMissingHelpers; f != nil {
		return f(t)
	}
	return nil, ""
}

// SteerArgvPrefix renders the STEERABLE launch — the interactive session, not the
// headless one-shot.
//
// Reports false when the tool has no steer_exec, i.e. it has no session to open.
// A caller that wants to interrupt an agent must be told that plainly rather than
// handed a one-shot that will exit before the first steer arrives.
func (t Tool) SteerArgvPrefix(modelID string) ([]string, bool) {
	return t.SteerArgvPrefixWithWorkspace("", modelID)
}

// SteerArgvPrefixWithWorkspace is SteerArgvPrefix with an optional declared
// workspace binding rendered immediately after the binary.
func (t Tool) SteerArgvPrefixWithWorkspace(workspace, modelID string) ([]string, bool) {
	tmpl := t.CLI.Launch.SteerExec
	if strings.TrimSpace(tmpl) == "" {
		return nil, false
	}
	// The steer template may carry {prompt} (agy -i takes an opening prompt) or
	// not (codex/opencode open an empty session). Both are legal; the caller
	// appends the prompt only when the template asked for it.
	argv := t.renderLaunch(tmpl, workspace, modelID, "", PromptToken)
	out := argv[1:]
	for i, arg := range out {
		if arg == PromptToken {
			out = append(out[:i], out[i+1:]...)
			break
		}
	}
	return out, true
}

// SteerTakesPrompt reports whether the steerable launch accepts an opening prompt
// on the command line (agy -i does; codex and opencode open an empty session).
func (t Tool) SteerTakesPrompt() bool {
	return strings.Contains(t.CLI.Launch.SteerExec, PromptToken)
}

// ArgvPrefix renders everything between the binary and the prompt, for
// launchers that append the prompt themselves.
//
// It reports false when the template has no {prompt}, or when {prompt} is
// not the final token. Both cases mean the launcher cannot simply append —
// and quietly appending anyway would hand the task text to the wrong flag.
func (t Tool) ArgvPrefix(modelID string) ([]string, bool) {
	return t.ArgvPrefixWithWorkspace("", modelID)
}

func (t Tool) ArgvPrefixWithWorkspace(workspace, modelID string) ([]string, bool) {
	if t.CLI.Launch.Exec == "" || !strings.Contains(t.CLI.Launch.Exec, PromptToken) {
		return nil, false
	}
	argv := t.ArgvWithWorkspace(workspace, modelID, PromptToken)
	if len(argv) < 2 || argv[len(argv)-1] != PromptToken {
		return nil, false
	}
	return argv[1 : len(argv)-1], true
}

// CanFork reports whether the tool declares a native context-inheriting fork.
func (t Tool) CanFork() bool { return strings.TrimSpace(t.CLI.Launch.ForkExec) != "" }

// CurrentSession returns the tool's current session id from the first SessionEnv
// var that is set, or "" — the id needed to fork THIS session rather than start
// a fresh one.
func (t Tool) CurrentSession() string {
	for _, k := range t.CLI.Launch.SessionEnv {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// ForkArgv renders the ForkExec template. Like Argv, but also substitutes
// {session} with the current session id.
func (t Tool) ForkArgv(modelID, session, prompt string) []string {
	return t.ForkArgvWithWorkspace("", modelID, session, prompt)
}

// ForkArgvWithWorkspace is ForkArgv with an optional declared workspace
// binding rendered immediately after the binary.
func (t Tool) ForkArgvWithWorkspace(workspace, modelID, session, prompt string) []string {
	return t.renderLaunch(t.CLI.Launch.ForkExec, workspace, modelID, session, prompt)
}

// ForkArgvPrefix is ArgvPrefix for the fork template: the argv between the binary
// and the trailing {prompt}, with {session}/{model} already substituted. Returns
// false when the tool declares no ForkExec (delegate self then falls back).
func (t Tool) ForkArgvPrefix(modelID, session string) ([]string, bool) {
	return t.ForkArgvPrefixWithWorkspace("", modelID, session)
}

// ForkArgvPrefixWithWorkspace is ForkArgvPrefix with an optional declared
// workspace binding rendered immediately after the binary.
func (t Tool) ForkArgvPrefixWithWorkspace(workspace, modelID, session string) ([]string, bool) {
	if t.CLI.Launch.ForkExec == "" || !strings.Contains(t.CLI.Launch.ForkExec, PromptToken) {
		return nil, false
	}
	argv := t.ForkArgvWithWorkspace(workspace, modelID, session, PromptToken)
	if len(argv) < 2 || argv[len(argv)-1] != PromptToken {
		return nil, false
	}
	return argv[1 : len(argv)-1], true
}

// Model is an inference backend.
type Model struct {
	RecordLifecycle `yaml:",inline" schema:"-"`
	Name            string   `yaml:"name" json:"name" doc:"canonical model name"` // the alias clients pass
	Aliases         []string `yaml:"aliases,omitempty" json:"aliases,omitempty" doc:"alternate accepted names"`
	Display         string   `yaml:"display,omitempty" json:"display,omitempty" doc:"human-facing label"`
	// Kind is HOW YOU AUTHENTICATE: subscription | api | local.
	Kind string `yaml:"kind,omitempty" json:"kind,omitempty" doc:"authentication mode"`

	// Billing is HOW YOU PAY: metered | flat | free. Optional — when empty it is
	// derived from Kind by BillingMode(), reproducing the old collapsed behaviour, so
	// no existing model needs touching.
	//
	// It exists because z.ai's GLM Coding Plan is flat-rate billing over an API key,
	// and no single value of Kind can say that. See the constants above.
	Billing string `yaml:"billing,omitempty" json:"billing,omitempty" doc:"billing mode"`

	Source string `yaml:"source,omitempty" json:"source,omitempty" doc:"model source: cloud or local"`

	Provider     string `yaml:"provider,omitempty" json:"provider,omitempty" doc:"inference provider"`
	BaseURL      string `yaml:"base_url,omitempty" json:"base_url,omitempty" doc:"provider API base URL"`
	AgentCardURL string `yaml:"agent_card_url,omitempty" json:"agent_card_url,omitempty" doc:"A2A agent card URL"`
	APIKeyRef    string `yaml:"api_key_ref,omitempty" json:"api_key_ref,omitempty" doc:"credential-store key name"`
	// UpstreamID is the provider-side model id — the value handed to a
	// tool's --model flag. Its YAML key is `model:`, matching the asset
	// registry's column.
	UpstreamID string `yaml:"model,omitempty" json:"model,omitempty" doc:"default provider-side model id"`

	// ToolIDs override UpstreamID for a specific tool, because THE ID A MODEL
	// ANSWERS TO IS A PROPERTY OF THE TOOL, NOT OF THE MODEL.
	//
	// One model, three spellings, all live today:
	//
	//   aider/opencode  deepseek/deepseek-v4-pro   (litellm wants provider/model)
	//   ycode           deepseek-v4-pro            (it detects the provider itself)
	//   agy             Gemini 3.1 Pro (High)      (a display string, not a slug)
	//
	// Treating UpstreamID as one global value made ycode's bindings dead on
	// arrival: the registry handed it litellm's prefixed form and ycode rejected
	// it, while the same model worked perfectly when ycode was run by hand. That
	// is the whole dead-binding failure mode again, and `agents verify --live`
	// caught it within a minute of the tool being registered.
	//
	// Keyed by TOOL name. Absent → UpstreamID.
	ToolIDs map[string]string `yaml:"ids,omitempty" json:"ids,omitempty" doc:"tool-specific provider-side model ids"`

	// Env is KEY=VALUE pairs this MODEL needs in its launch environment —
	// an opt-in provider route's own switches, not the tool's. The launcher
	// appends them (after the tool's cli.launch.env) only when this model is
	// the bound one, so a native launch — no model bound, or a native model
	// with no env — renders byte-identical with none of these present.
	// Literal pairs only: no placeholders, no credentials (a credential
	// travels through api_key_ref + credential_env/key_env, never here).
	Env []string `yaml:"env,omitempty" json:"env,omitempty" doc:"KEY=VALUE pairs appended to the launch env only when this model is bound (provider route switches; literal values only)"`

	// Family and Version make the canonical name version-explicit. The
	// catalog derives the floating family alias from them: `opus` names
	// whichever member of family `opus` has the highest Version. A record
	// therefore stores `claude:opus5`, which is true forever, while the
	// convenient `opus` re-points on its own when a release lands.
	//
	// Family is declared, never parsed out of the name: `kimi-k2.7-code`
	// and `kimi-k2.6` are separate product lines, and no amount of clever
	// suffix-stripping gets that right.
	Family  string `yaml:"family,omitempty" json:"family,omitempty" doc:"version-independent product family"`
	Version string `yaml:"version,omitempty" json:"version,omitempty" doc:"version within the product family"`

	// Band is the model's capability peg, 1 (basic) to MaxBand (frontier); 0 is
	// unpegged. It is normalized ACROSS providers — a provider's own tier
	// ladder is never mapped positionally, so four vendor tiers may all
	// land in one band. Agents inherit it; they never carry their own.
	Band int `yaml:"band,omitempty" json:"band,omitempty" doc:"normalized capability band"`

	// BandSource says whether the band was MEASURED or merely DECLARED, and it
	// exists because the fleet has already been burned once by not knowing.
	//
	// "declared" is a considered guess from provider tier + priors. "measured"
	// means the model was run up a difficulty ladder and pegged at the highest
	// rung it reliably cleared — which is the only thing a band actually means.
	//
	// The distinction is load-bearing: a quiz cannot validate a band. Every agent
	// in this fleet scores 5/5 on L1-difficulty questions, so passing an easy test
	// is evidence of nothing. A band is the highest rung you CLEAR, not a score,
	// and until a model has failed something it has not been placed.
	//
	// Empty means declared. Nothing should present an unmeasured band as fact.
	BandSource string `yaml:"band_source,omitempty" json:"band_source,omitempty" doc:"evidence supporting the capability band"`

	// BandSeason is the season the peg was set. Under the band ladder a peg is
	// only a SEED for the agents bound to this model, and it expires
	// SeatSeasons after it was set unless their gates confirm it. A peg with
	// no season is unclocked: it is reported as such, never silently aged.
	BandSeason int `yaml:"band_season,omitempty" json:"band_season,omitempty" doc:"season the capability band peg was set"`

	// Tier is the provider's own word for its tier, carried from an org
	// overlay. It is not Band and is not routable.
	Tier string `yaml:"tier,omitempty" json:"tier,omitempty" doc:"provider-native tier name"`

	// Plan names the subscription plan (a record under plans/) this model is
	// PAID THROUGH — the seat, not the vendor of the weights: a Claude model
	// served by agy draws on the Google plan, not the Anthropic one. Empty or
	// dangling means unknown, and unknown is fail-open everywhere it is read
	// (see Plan and PlanTierRank).
	Plan          string       `yaml:"plan,omitempty" json:"plan,omitempty" doc:"subscription plan id the model is billed through (plans/)"`
	Usage         []UsageProbe `yaml:"usage,omitempty" json:"usage,omitempty" doc:"usage probes for this model"`
	Capabilities  []string     `yaml:"capabilities,omitempty" json:"capabilities,omitempty" doc:"declared model capabilities"`
	Domain        []string     `yaml:"domain,omitempty" json:"domain,omitempty" doc:"preferred task domains"`
	ContextLength int64        `yaml:"context_length,omitempty" json:"context_length,omitempty" doc:"maximum context length"`
	Price         float64      `yaml:"price,omitempty" json:"price,omitempty" doc:"relative provider price"`

	// Quality is the model's overall capability prior in [0,1]; Spec holds
	// per-capability adjustments where a model is notably stronger or
	// weaker than its tier. CostMicro is the relative per-turn cost the
	// routing objective divides by. All three are read by the capability
	// matrix.
	Quality   float64            `yaml:"quality,omitempty" json:"quality,omitempty" doc:"overall capability prior"`
	CostMicro int64              `yaml:"cost_micro,omitempty" json:"cost_micro,omitempty" doc:"relative per-turn cost"`
	Spec      map[string]float64 `yaml:"spec,omitempty" json:"spec,omitempty" doc:"per-capability adjustments"`

	XHosts []ModelHost `yaml:"x_hosts,omitempty" json:"x_hosts,omitempty" doc:"paired hosts serving the model"`

	Prefs ReaderPrefs `yaml:"prefs,omitempty" json:"prefs,omitzero" doc:"declared reader preferences"`

	// Derived holds names the catalog computed at load — today, the family
	// alias. It is a function of the whole catalog, not of this entry, so
	// it is never persisted (`yaml:"-"`): writing it back would freeze a
	// pointer that is supposed to float.
	Derived []string `yaml:"-" json:"derived,omitempty"`

	Ring assetring.Ring `yaml:"-" json:"ring"`
}

// ModelHost names a paired host serving a projected local model.
type ModelHost struct {
	Host  string `yaml:"host" json:"host" doc:"paired host name"`
	Owner string `yaml:"owner,omitempty" json:"owner,omitempty" doc:"host owner"`
}

// Target is the id passed to a tool's model flag: the provider-side id
// when known, else the alias itself.
//
// Prefer TargetFor: the id a model answers to depends on WHICH TOOL is asking.
func (m Model) Target() string {
	if m.UpstreamID != "" {
		return m.UpstreamID
	}
	return m.Name
}

// TargetFor is the id THIS TOOL will accept for this model.
//
// The same model is spelled differently by different harnesses — litellm wants
// `deepseek/deepseek-v4-pro`, ycode wants `deepseek-v4-pro`, agy wants
// `Gemini 3.1 Pro (High)`. A registry that stores one global id hands the wrong
// string to somebody, and a wrong model id is a DEAD BINDING: it looks perfectly
// healthy until an agent tries to speak.
func (m Model) TargetFor(tool string) string {
	if id, ok := m.ToolIDs[tool]; ok && id != "" {
		return id
	}
	return m.Target()
}

// AgentFile is the on-disk envelope for agents. It mirrors the asset
// registry's shape, where one file may declare several agents.
type AgentFile struct {
	New      bool    `yaml:"new,omitempty" json:"new,omitempty"`
	LogLevel string  `yaml:"log_level,omitempty" json:"log_level,omitempty"`
	Agents   []Agent `yaml:"agents" json:"agents"`
}

// AgentBinding routes an inbound chat identity to an agent. Channel-only rows
// are defaults for that channel; a row with both Channel and Sender wins for
// that peer. A row with neither is the global default. The shape intentionally
// matches the body of an agent fence, so the fence can be passed to the fleet
// parser without translation.
type AgentBinding struct {
	Channel string `yaml:"channel,omitempty" json:"channel,omitempty" doc:"chat channel name"`
	Sender  string `yaml:"sender,omitempty" json:"sender,omitempty" doc:"peer identity within the channel"`
	Agent   string `yaml:"agent" json:"agent" doc:"agent name to route to"`
}

const (
	PermissionAuto   = "auto"
	PermissionAsk    = "ask"
	PermissionReview = "review"
	PermissionDeny   = "deny"
)

// Agent is a tool bound to a model, under a nickname.
type Agent struct {
	ID              string   `yaml:"id,omitempty" json:"id,omitempty" doc:"stable member id"`
	Previous        []string `yaml:"previous_names,omitempty" json:"previous_names,omitempty" schema:"-"`
	RecordLifecycle `yaml:",inline" schema:"-"`
	Name            string   `yaml:"name" json:"name" doc:"canonical agent name"` // the primary nickname
	Aliases         []string `yaml:"aliases,omitempty" json:"aliases,omitempty" doc:"alternate accepted names"`
	Display         string   `yaml:"display,omitempty" json:"display,omitempty" doc:"human-facing label"`
	Description     string   `yaml:"description,omitempty" json:"description,omitempty" doc:"purpose of the agent"`

	// Nick is the agent's human name — the one you say out loud. Leave it
	// empty and the catalog assigns one deterministically from the binding,
	// so every agent has a memorable handle without anyone naming it.
	Nick string `yaml:"nick,omitempty" json:"nick,omitempty" doc:"human name used in conversation"`

	Tool  string `yaml:"tool" json:"tool" doc:"bound tool name"`    // → Tool.Name
	Model string `yaml:"model" json:"model" doc:"bound model name"` // → Model.Name

	// Workdir is the default directory for chat/delegate launches. An explicit
	// --cwd still wins, which lets a caller temporarily work elsewhere.
	Workdir    string         `yaml:"workdir,omitempty" json:"workdir,omitempty" doc:"default working directory for launches"`
	Permission string         `yaml:"permission" json:"permission" doc:"permission mode: auto, ask, review, or deny"`
	Notify     bool           `yaml:"notify,omitempty" json:"notify,omitempty" doc:"notify this agent about inbound work"`
	Bindings   []AgentBinding `yaml:"bindings,omitempty" json:"bindings,omitempty" doc:"inbound channel and sender routing rules"`
	Avatar     string         `yaml:"avatar,omitempty" json:"avatar,omitempty" doc:"avatar URL or asset reference"`

	// Effort is the reasoning-effort level this binding is DECLARED to run at
	// (e.g. low, medium, high). It is a property of the binding, not of the
	// model (the same model may run at different efforts under different
	// tools) nor of the tool (one tool serves many models). Empty = the tool's
	// own default, untouched. The model door (cligw) passes it to the CLI —
	// claude `--effort L`, codex `-c model_reasoning_effort="L"` — refuses a
	// tool with no known effort flag, and freezes it into the sticky identity.
	Effort string `yaml:"effort,omitempty" json:"effort,omitempty" doc:"declared reasoning effort (low, medium, high, …); empty = the tool's default"`

	// A CASCADE agent (band_source: cascade) is not a plain tool:model binding.
	// It runs a cheap Base agent and, when the base gets stuck, escalates through
	// Escalation (a ladder of agent names, tried in order — e.g. an L3 then an L4)
	// for a content-full steer. It SERVES at Band via that ladder while running
	// cheap most of the time. When Base is set, Model is ignored.
	Base       string   `yaml:"base,omitempty" json:"base,omitempty" doc:"base agent for a cascade"`
	Escalation []string `yaml:"escalation,omitempty" json:"escalation,omitempty" doc:"cascade escalation ladder"`

	// Band + BandSource are the SERVED band of a cascade agent (BandSource
	// "cascade") — the level the ladder REACHES, not the base model's peg. This
	// is the one legitimate agent-level band: it is the cascade's contract, not a
	// stored model peg that would rot. For a plain tool:model agent these are
	// empty and the band is inherited from the model, as always.
	Band       int    `yaml:"band,omitempty" json:"band,omitempty" doc:"served capability band for a cascade"`
	BandSource string `yaml:"band_source,omitempty" json:"band_source,omitempty" doc:"source of the served band"`

	// Ratings, Certificates and Seat are the band ladder's EVIDENCE (see
	// ladder.go). The band itself is derived from them and never stored: an
	// agent holds band n only while every gate G1..Gn holds.
	Ratings      *DutyRatings  `yaml:"ratings,omitempty" json:"ratings,omitempty" doc:"duty ratings (code, manage, judge)"`
	Certificates []Certificate `yaml:"certificates,omitempty" json:"certificates,omitempty" doc:"passed certification suites, bound to model and season"`
	Seat         *Seat         `yaml:"seat,omitempty" json:"seat,omitempty" doc:"operator or provisional band seat; a seed that expires"`

	Role        *AgentRole        `yaml:"role,omitempty" json:"role,omitempty" doc:"permissions and scope"`
	Ledger      *AgentLedger      `yaml:"ledger,omitempty" json:"ledger,omitempty" doc:"operational reliability record"`
	Instruction *AgentInstruction `yaml:"instruction,omitempty" json:"instruction,omitempty" doc:"standing instruction"`
	Functions   []string          `yaml:"functions,omitempty" json:"functions,omitempty" doc:"available function kits"`

	// ClonedFrom and ClonedAt record that this agent was BRANCHED off another,
	// and when.
	//
	// An agent is a singleton identity — one conversation store, one kb
	// attribution, one bus cursor — so two concurrent tasks cannot be given to
	// one agent without mixing their context, and mixed context produces
	// confidently wrong answers. Parallelism is therefore expressed as MORE
	// AGENTS, and a clone is how you get one that starts from somewhere rather
	// than from nothing: it inherits its parent's context as of ClonedAt and
	// diverges from that moment on.
	//
	// The provenance is kept because the alternative is a fleet of same-binding
	// agents with no way to tell which was the original, which was branched off
	// what, or when their histories parted.
	ClonedFrom string `yaml:"cloned_from,omitempty" json:"cloned_from,omitempty" doc:"parent agent name"`
	ClonedAt   string `yaml:"cloned_at,omitempty" json:"cloned_at,omitempty" doc:"clone creation time"`

	// Ephemeral marks a clone minted for ONE task, to be removed when that task
	// closes. It is hidden from `agents list` unless --all, because a fleet
	// roster listing every in-flight task's worker is a roster nobody reads.
	// Task, when set, names the work it was minted for.
	Lifecycle *AgentLifecycle `yaml:"lifecycle,omitempty" json:"lifecycle,omitempty" doc:"work owning this ephemeral definition"`
	Ephemeral bool            `yaml:"ephemeral,omitempty" json:"ephemeral,omitempty" doc:"whether the agent exists for one task"`
	Task      string          `yaml:"task,omitempty" json:"task,omitempty" doc:"task assigned to an ephemeral agent"`

	Prefs ReaderPrefs `yaml:"prefs,omitempty" json:"prefs,omitzero" doc:"declared reader preferences"`

	// AutoNick and Derived are computed by the catalog at load: the
	// assigned human name (when Nick is empty) and the floating family
	// alias (`claude-opus` for a binding on `opus5`). Both are functions
	// of the whole catalog, so neither is ever persisted.
	// Unavailable is derived from retired dependencies; it never retires this identity.
	Unavailable string   `yaml:"-" json:"unavailable,omitempty"`
	AutoNick    string   `yaml:"-" json:"auto_nick,omitempty"`
	Derived     []string `yaml:"-" json:"derived,omitempty"`

	Ring assetring.Ring `yaml:"-" json:"ring"`
}

// IsCascade reports whether this agent is a composite cascade (a cheap Base that
// escalates through a ladder), as opposed to a plain tool:model binding.
func (a *Agent) IsCascade() bool {
	return a.BandSource == "cascade" && a.Base != ""
}

type AgentRole struct {
	Skills       []string `yaml:"skills,omitempty" json:"skills,omitempty" doc:"skills assigned to the role"`
	AllowedTools []string `yaml:"allowed_tools,omitempty" json:"allowed_tools,omitempty" doc:"tools permitted for the role"`
	Scope        string   `yaml:"scope,omitempty" json:"scope,omitempty" doc:"role responsibility boundary"`
}

type AgentLedger struct {
	Reliability string `yaml:"reliability,omitempty" json:"reliability,omitempty" doc:"operability prior"`
	Notes       string `yaml:"notes,omitempty" json:"notes,omitempty" doc:"reliability notes"`
}

type AgentInstruction struct {
	Content string `yaml:"content,omitempty" json:"content,omitempty" doc:"instruction text"`
}

// MatrixKey is the agent's identity: tool:model. Every nickname for the
// same binding yields the same key, which is why aliasing never
// fragments the capability matrix.
func (a Agent) MatrixKey() string { return a.Tool + ":" + a.Model }

// names returns an entry's canonical name followed by its aliases.
func EntryNames(name string, aliases []string) []string {
	out := make([]string, 0, len(aliases)+1)
	if name != "" {
		out = append(out, name)
	}
	seen := map[string]bool{name: true}
	for _, a := range aliases {
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// names returns the tool's canonical name and every alias.
func (t Tool) Names() []string { return EntryNames(t.Name, t.Aliases) }

// names returns the model's canonical name and every alias it answers to,
// including the catalog-derived family alias.
func (m Model) Names() []string {
	return EntryNames(m.Name, append(append([]string{}, m.Aliases...), m.Derived...))
}

// names returns the agent's canonical nickname and every alias it answers
// to: declared aliases, its human name, and the catalog-derived family
// alias. One list, so every resolver — whois, chat, meet, weave — sees the
// same set of names without knowing which were declared and which derived.
func (a Agent) Names() []string {
	extra := append([]string{}, a.Aliases...)
	extra = append(extra, a.ID)
	extra = append(extra, a.Previous...)
	if n := a.NickName(); n != "" {
		extra = append(extra, n)
	}
	return EntryNames(a.Name, append(extra, a.Derived...))
}

// NickName is the agent's human name: the one it was given, else the one
// the catalog assigned it.
func (a Agent) NickName() string {
	if a.Nick != "" {
		return a.Nick
	}
	return a.AutoNick
}

func SortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// EventsArgv renders the tool's event-channel flag for a given path, or nil when
// the tool cannot stream events (which is every third-party CLI we have).
func (t Tool) HasEventsArg() bool { return strings.TrimSpace(t.CLI.Launch.EventsArg) != "" }

// EventsStdoutArgv renders the fixed argv that puts a tool's event stream on
// stdout. No {path}: these tools take no path, which is the whole difference.
func (t Tool) EventsStdoutArgv() []string {
	f := strings.Fields(strings.TrimSpace(t.CLI.Launch.EventsStdout))
	if len(f) == 0 {
		return nil
	}
	return f
}

func (t Tool) EventsArgv(path string) []string {
	tmpl := strings.TrimSpace(t.CLI.Launch.EventsArg)
	if tmpl == "" || strings.TrimSpace(path) == "" {
		return nil
	}
	var out []string
	for _, f := range strings.Fields(tmpl) {
		out = append(out, strings.ReplaceAll(f, "{path}", path))
	}
	return out
}

// ReportsTurnEnd says whether this tool tells us when a turn is over, instead of
// leaving us to infer it from silence.
//
// EITHER ROUTE COUNTS. This used to read EventsArg alone, which was true when
// ycode's side-channel file was the only way a tool could speak — and became
// wrong the moment a stdout streamer was declarable. Left as it was, claude,
// codex and agy would each stream a perfectly good turn boundary while this
// reported them silent, and every caller would keep paying the 25-second tax to
// re-derive a fact already on the wire.
func (t Tool) ReportsTurnEnd() bool {
	return t.StreamsEvents() && t.CLI.Launch.EventsDone.Declared() || strings.TrimSpace(t.CLI.Launch.EventsArg) != ""
}

// BillingMode returns how this model is paid for, deriving it from Kind when the
// Billing field is absent.
//
// The derivation reproduces exactly what the collapsed enum used to mean, which is what
// makes this a purely additive change: a model written before `billing:` existed keeps
// its old semantics with no edit.
//
//	subscription -> flat      (a seat you already paid for)
//	api          -> metered   (you pay per token)
//	local        -> free      (your own hardware)
func (m Model) BillingMode() string {
	switch m.Billing {
	case BillingMetered, BillingFlat, BillingFree, BillingFlatThenMetered:
		return m.Billing
	}
	switch m.Kind {
	case ModelKindSubscription:
		// A vendor seat overruns into pay-as-you-go rather than blocking — that is how
		// Anthropic Max/Pro and Codex behave, and they are every subscription we have.
		// Defaulting to the SILENT-COST mode rather than the loud one is deliberate: if
		// the guess is wrong the operator is warned about a bill that cannot arrive,
		// which is a harmless false alarm. The other way round, the warning is missing
		// exactly when the money is moving.
		return BillingFlatThenMetered
	case ModelKindLocal:
		return BillingFree
	case ModelKindAPI:
		return BillingMetered
	}
	return ""
}

// OverrunsIntoMoney reports whether exhausting this model's quota starts BILLING rather
// than blocking. The one thing an unattended run needs to know before it starts.
func (m Model) OverrunsIntoMoney() bool {
	return m.BillingMode() == BillingFlatThenMetered
}

// MarginalCostMicro is the cost of the NEXT token — the only cost a routing decision
// can actually act on, and not always CostMicro.
//
// Under a FLAT plan no invoice moves when you use it, so the naive reading is "free at
// the margin, prefer it over everything". THAT IS WRONG, and a test caught it: pricing
// every flat plan at a constant floor made a premium Opus/Codex SEAT marginally cheaper
// than metered DeepSeek, so the router would have sent every trivial task to the most
// expensive model in the fleet — inverting the whole point of the band ladder
// ("don't send a premium model to add a line of YAML").
//
// The thing a flat plan is short of is QUOTA, and quota scarcity SCALES WITH THE MODEL.
// A premium seat's quota is precious; a commodity seat's is not. Burning Opus quota on
// a YAML edit is expensive even though no invoice moves.
//
// So a flat plan is a DISCOUNT ON ITS OWN LIST PRICE, never a flat floor:
//
//	metered  -> CostMicro                      (you pay per token)
//	flat     -> CostMicro * FlatPlanDiscount   (prepaid, but the quota is finite)
//	free     -> 0                              (your own hardware)
//
// That keeps both truths at once: a flat model beats a METERED PEER of the same class
// (using capacity you already bought is not a saving to forgo), while a premium seat
// still costs more than a commodity one (its quota is worth more).
func (m Model) MarginalCostMicro() int64 {
	switch m.BillingMode() {
	case BillingFree:
		return 0
	case BillingFlat, BillingFlatThenMetered:
		// Below quota these price identically — the seat is bought either way. They
		// differ in what happens when it runs out (blocked vs billed), which is a
		// failure mode, not a price. See the billing constants.
		c := m.CostMicro * FlatPlanDiscountNum / FlatPlanDiscountDen
		if c < 1 && m.CostMicro > 0 {
			c = 1 // a priced model never becomes literally free
		}
		return c
	default:
		return m.CostMicro
	}
}

// FlatPlanDiscount — what a prepaid seat is worth at the margin, as a fraction of its
// list price. Half: real, but nowhere near free, because the quota is finite.
const (
	FlatPlanDiscountNum = 1
	FlatPlanDiscountDen = 2
)

// ACPReadOnlyNone is the ACPReadOnly value of a tool without such a mode.
const ACPReadOnlyNone = "none"

// ToolUnsafe is a tool's declared kill-switch spelling.
type ToolUnsafe struct {
	Canonical string              `yaml:"canonical,omitempty" json:"canonical,omitempty" doc:"the tool's single kill-switch flag kept by normalization"`
	Values    map[string][]string `yaml:"values,omitempty" json:"values,omitempty" doc:"flag to values that disable the tool's approval gate or sandbox"`
	// Env covers a tool whose approval gate is an environment variable.
	Env map[string]ToolUnsafeEnv `yaml:"env,omitempty" json:"env,omitempty" doc:"environment variables of the launch that disable the tool's approval gate, with their safe values"`
	// ReadOnlyArgs are the tool's own switches against writing.
	ReadOnlyArgs []string `yaml:"read_only_args,omitempty" json:"read_only_args,omitempty" doc:"flags added to a read-only launch"`
	// OneShot marks a headless launch that never asks and has no safe mode.
	OneShot bool `yaml:"one_shot,omitempty" json:"one_shot,omitempty" doc:"the headless launch (exec) runs every action without asking and has no safe mode"`
}

// ToolUnsafeEnv names the safe values of one environment variable. An empty one
// leaves the launch as it is. A launch env that carries another value than these
// counts as a kill-switch.
type ToolUnsafeEnv struct {
	ReadOnly string `yaml:"read_only,omitempty" json:"read_only,omitempty" doc:"value for a launch that must not write"`
	Ask      string `yaml:"ask,omitempty" json:"ask,omitempty" doc:"value for a launch that asks before it acts"`
}

// ToolManaged is a tool recipe's pinned install: the vendor's published
// artifact per platform, verified by digest and cached by binmgr.
type ToolManaged struct {
	// Source records WHERE the vendor publishes the artifact — informational,
	// for the operator reading the recipe: github-release, vendor-url, npm,
	// pypi. The URL in each asset is what is fetched.
	Source string `yaml:"source,omitempty" json:"source,omitempty" doc:"where the vendor publishes: github-release, vendor-url, npm, pypi"`
	// Version is the pinned release; {version} in asset URLs expands to it.
	// Never "latest": there is nothing to pin otherwise.
	Version string `yaml:"version" json:"version" doc:"pinned vendor version; {version} in asset urls expands to it"`
	// License is the vendor's licence for the artifact (an SPDX id, or the
	// vendor's terms when the binary is proprietary). Download + exec only;
	// nothing is vendored.
	License string `yaml:"license" json:"license" doc:"vendor licence of the downloaded artifact (SPDX id or terms); download+exec only"`
	// LicenseURL points at the licence text or terms.
	LicenseURL string `yaml:"license_url,omitempty" json:"license_url,omitempty" doc:"where the licence or terms are published"`
	// Checksums is the vendor's published SHA-256 list URL template. A managed
	// upgrade refuses recipes without it; {version} expands to the candidate.
	Checksums string `yaml:"checksums,omitempty" json:"checksums,omitempty" doc:"vendor SHA-256 list URL template used for managed upgrades; {version} expands to the candidate"`
	// Env is KEY=VALUE pairs every launch of the managed binary sets — the
	// tool's own self-update switch, so the pin stays the pin.
	Env []string `yaml:"env,omitempty" json:"env,omitempty" doc:"KEY=VALUE set on every launch (the vendor's self-update switch)"`
	// Assets are keyed by goos/goarch ("darwin/arm64").
	Assets map[string]ToolManagedAsset `yaml:"assets" json:"assets" doc:"per-platform artifacts keyed goos/goarch"`
	// Notes is free text: how the digests were verified, what the artifact
	// contains, why a platform is missing.
	Notes string `yaml:"notes,omitempty" json:"notes,omitempty" doc:"provenance and verification notes"`
	// Service marks a pin whose binary is a server bashy or outpost STARTS
	// (a homeserver, a gateway). Service pins answer to the supply-chain
	// policy: only bashy-CI builds signed keylessly with Sigstore run, so a
	// service pin without Sigstore is UNVERIFIED and is refused at install
	// and at service enable/start.
	Service bool `yaml:"service,omitempty" json:"service,omitempty" doc:"the binary is a server bashy starts; requires sigstore"`
	// Sigstore is the keyless signing identity every asset must carry.
	// binmgr verifies the bundle over the downloaded bytes before install.
	Sigstore *ToolSigstore `yaml:"sigstore,omitempty" json:"sigstore,omitempty" doc:"keyless Sigstore identity every asset must be signed by"`
}

// ToolSigstore is a pin's keyless signing identity (cosign keyless, GitHub
// Actions OIDC). Identity and issuer are compared EXACTLY.
type ToolSigstore struct {
	Identity string `yaml:"identity" json:"identity" doc:"exact certificate SAN: https://github.com/OWNER/REPO/.github/workflows/FILE@refs/..."`
	Issuer   string `yaml:"issuer" json:"issuer" doc:"exact OIDC issuer: https://token.actions.githubusercontent.com"`
	// Bundle locates each asset's bundle: empty = asset URL + ".sigstore.json";
	// a suffix starting with "." is appended to the asset URL; an https URL
	// expands {version} and {asset} (the asset URL's basename).
	Bundle string `yaml:"bundle,omitempty" json:"bundle,omitempty" doc:"bundle URL ({version} {asset}) or asset-URL suffix; default .sigstore.json"`
}

// ToolManagedAsset is one platform's artifact.
type ToolManagedAsset struct {
	URL string `yaml:"url" json:"url" doc:"download URL; {version} expands to the pinned version"`
	// Exactly one digest is required. sha256 is preferred; sha512 is for
	// vendors that publish only sha512 (Antigravity).
	SHA256 string `yaml:"sha256,omitempty" json:"sha256,omitempty" doc:"hex sha256 of the downloaded file"`
	SHA512 string `yaml:"sha512,omitempty" json:"sha512,omitempty" doc:"hex sha512 of the downloaded file, when the vendor publishes no sha256"`
	// Member is the executable's path or basename inside an archive; empty
	// means the download is the raw binary.
	Member string `yaml:"member,omitempty" json:"member,omitempty" doc:"executable inside a .zip/.tar.gz; empty = raw binary"`
	// Tree unpacks the whole archive (a tool that needs its sibling files)
	// and runs Entrypoint inside it.
	Tree       bool   `yaml:"tree,omitempty" json:"tree,omitempty" doc:"unpack the whole archive instead of one member"`
	Entrypoint string `yaml:"entrypoint,omitempty" json:"entrypoint,omitempty" doc:"executable path inside the unpacked tree (tree only)"`
}

// ToolACPTurns says how one turn of a session is run and read. The tool prints
// one JSON object per line; Session and Text name top-level fields in it.
type ToolACPTurns struct {
	Prompt  string `yaml:"prompt" json:"prompt" doc:"long option that takes the prompt, joined with ="`
	Resume  string `yaml:"resume" json:"resume" doc:"flag before the id of the session to go on with"`
	Session string `yaml:"session" json:"session" doc:"output field with the session id"`
	Text    string `yaml:"text" json:"text" doc:"output field with the answer"`
}

// ToolACPAdapter pins the ACP agent process for a tool's acp_exec.
type ToolACPAdapter struct {
	// ID is the ACP-registry agent id (lowercase, hyphens), e.g. claude-acp.
	ID string `yaml:"id" json:"id" doc:"ACP-registry agent id"`
	// Name and Description are the registry's display fields.
	Name        string `yaml:"name,omitempty" json:"name,omitempty" doc:"registry display name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty" doc:"registry one-line description"`
	// Repository is the adapter's source repository.
	Repository string   `yaml:"repository,omitempty" json:"repository,omitempty" doc:"adapter source repository URL"`
	Authors    []string `yaml:"authors,omitempty" json:"authors,omitempty" doc:"adapter authors"`
	// Source is where the release is published. Only npm is distributed by
	// the registry for these three today.
	Source string `yaml:"source" json:"source" doc:"where the release is published: npm"`
	// Package is the npm package name, without a version.
	Package string `yaml:"package" json:"package" doc:"npm package name, unversioned"`
	// Version is the pinned release. Never a dist-tag.
	Version string `yaml:"version" json:"version" doc:"pinned adapter release (X.Y.Z)"`
	// License is the adapter's own licence (SPDX), and LicenseURL its text.
	License    string `yaml:"license" json:"license" doc:"adapter licence (SPDX id or terms)"`
	LicenseURL string `yaml:"license_url" json:"license_url" doc:"where the adapter licence is published"`
	// Bin is the executable the package installs and acp_exec runs. When it
	// equals the tool's own binary the tool speaks ACP natively (gemini --acp)
	// and the adapter is the tool's release itself.
	Bin string `yaml:"bin" json:"bin" doc:"executable the package installs (the ACP agent process)"`
	// Args are the arguments acp_exec passes after Bin; they are repeated in
	// the registry entry so an ACP client launches the same agent.
	Args []string `yaml:"args,omitempty" json:"args,omitempty" doc:"arguments after bin, as in acp_exec"`
	// Requires are host commands the adapter needs on PATH (node).
	Requires []string `yaml:"requires,omitempty" json:"requires,omitempty" doc:"host commands the adapter needs on PATH"`
	// Tarball is the published release artifact and its digests.
	Tarball ToolACPAdapterTarball `yaml:"tarball" json:"tarball" doc:"the pinned release tarball and its digests"`
	// Managed is the adapter's own pinned install. With it bashy downloads
	// the adapter itself; without it the operator installs the package.
	Managed *ToolManaged `yaml:"managed,omitempty" json:"managed,omitempty" doc:"pinned download of the adapter, installed by bashy on first use"`
	// Env is KEY=VALUE set for the adapter. {tool} is the path of the tool's
	// own program, so the adapter drives the pinned one and not a copy it
	// brings along; {model} is the bound model.
	Env []string `yaml:"env,omitempty" json:"env,omitempty" doc:"KEY=VALUE for the adapter; {tool} is the tool's own program, {model} the bound model"`
}

// ToolACPAdapterTarball is the release artifact a pinned adapter must match.
type ToolACPAdapterTarball struct {
	URL string `yaml:"url" json:"url" doc:"release tarball URL"`
	// SHA256 was computed over the downloaded tarball.
	SHA256 string `yaml:"sha256" json:"sha256" doc:"hex sha256 of the tarball"`
	// Integrity is the registry's own SRI digest (sha512-…), which npm and
	// npx verify on install; the sha256 above was cross-checked against it.
	Integrity string `yaml:"integrity,omitempty" json:"integrity,omitempty" doc:"registry SRI digest (sha512-base64) npm verifies on install"`
}

// UsageSignal is one deterministic vendor-message matcher, as data. The
// vendor's own words about a quota — the error excerpt a CLI prints, or a
// rate-limit response header — are matched by a Go regexp and parsed into a
// ParsedSignal. Rod not fish: vendor message knowledge lives in YAML records,
// never in Go branching.
type UsageSignal struct {
	ID     string `yaml:"id" json:"id" doc:"unique signal id on this record"`
	Match  string `yaml:"match" json:"match" doc:"Go regexp matched against the excerpt (or the header value when header is set); named capture groups feed reset/used_percent"`
	Header string `yaml:"header,omitempty" json:"header,omitempty" doc:"header name read instead of the excerpt, e.g. anthropic-ratelimit-unified-reset (case-insensitive)"`
	Kind   string `yaml:"kind" json:"kind" doc:"exhausted, rate-limited, or warning"`
	Window string `yaml:"window,omitempty" json:"window,omitempty" doc:"quota window the signal reports: 5h, day, week, month, or empty"`

	// UsedPercent is a capture-group name of Match (its captured text is the
	// number) or a literal percentage. Percent, not a fraction.
	UsedPercent string `yaml:"used_percent,omitempty" json:"used_percent,omitempty" doc:"capture group name or literal used percentage"`

	// Reset is a capture-group name of Match holding the vendor's reset
	// spelling, parsed per ResetLayout. ResetLayout is one of epoch, rfc3339,
	// relative, clock — or a Go reference-time layout applied in local time.
	Reset       string `yaml:"reset,omitempty" json:"reset,omitempty" doc:"capture group name holding the reset instant or delay"`
	ResetLayout string `yaml:"reset_layout,omitempty" json:"reset_layout,omitempty" doc:"epoch, rfc3339, relative, clock, or a Go time layout"`
}

type UsageProbe struct {
	ID      string           `yaml:"id" json:"id" doc:"unique probe id on this record"`
	Refresh string           `yaml:"refresh,omitempty" json:"refresh,omitempty" doc:"refresh interval, default 5m"`
	Run     Snippet          `yaml:"run" json:"run" doc:"Bash# usage probe"`
	Metrics []UsageMetricMap `yaml:"metrics,omitempty" json:"metrics,omitempty" doc:"JSON output mapping"`
}

type UsageMetricMap struct {
	Name   string `yaml:"name" json:"name" doc:"metric name from the usage vocabulary"`
	Value  string `yaml:"value" json:"value" doc:"jq expression for the numeric value"`
	Unit   string `yaml:"unit,omitempty" json:"unit,omitempty" doc:"literal unit or jq expression"`
	Window string `yaml:"window,omitempty" json:"window,omitempty" doc:"usage window"`
	Reset  string `yaml:"reset,omitempty" json:"reset,omitempty" doc:"jq expression for reset time"`
}

// EventsOutcome locates the verdict inside a tool's terminal event.
type EventsOutcome struct {
	// Path is a dotted path into the terminal event object — "is_error" for
	// claude, "result.status" for agy. Nesting differs per tool, so the path is
	// declared rather than assumed.
	Path string `yaml:"path,omitempty" json:"path,omitempty" doc:"dotted path to the outcome value"`
	// OK are the values at Path that MEAN success, rendered as strings so one
	// declaration covers a bool (`false`) and an enum (`SUCCESS`) alike.
	OK []string `yaml:"ok,omitempty" json:"ok,omitempty" doc:"values that mean success"`
}

// EventsDone matches the event that means a turn finished.
type EventsDone struct {
	// Field is the JSON key carrying the event kind — "type" for most, "event"
	// for agy. Empty defaults to "type", which is the majority spelling.
	Field string `yaml:"field,omitempty" json:"field,omitempty" doc:"JSON key carrying the event kind"`
	// Values are the kinds that mean the turn ENDED. Any match is a boundary.
	Values []string `yaml:"values,omitempty" json:"values,omitempty" doc:"event kinds that end a turn"`
}

// ToolIntegration declares how a tool takes outside guidance and tools, so
// bashy can enable its skills in ANY tool, built in or custom, from data
// rather than per-tool code. It is read by `bashy skill export --tool` and
// `--user`. Paths may use ~ and $VAR / ${VAR} / ${VAR:-default}, so a tool
// whose home is relocatable (CODEX_HOME, HERMES_HOME, CLAUDE_CONFIG_DIR) is
// described once and follows the variable.
type ToolIntegration struct {
	// Detect is a path whose existence means this user has set the tool up
	// (its config home, ~/.claude). User-scope exports write a tool's roots
	// only when it is detected, or when the tool is named explicitly — bashy
	// never creates a config dir for a tool the user does not have.
	Detect string `yaml:"detect,omitempty" json:"detect,omitempty" doc:"path whose existence means the tool is set up for this user"`
	// Skills are the Agent Skills (SKILL.md folder) roots the tool reads.
	Skills IntegrationSkills `yaml:"skills,omitempty" json:"skills" doc:"Agent Skills roots the tool reads"`
	// Instructions are instruction files the tool loads (AGENTS.md, CLAUDE.md,
	// QWEN.md, .goosehints, ...). An export appends one bashy-managed block,
	// replaced in place on re-export, never touching the rest of the file.
	Instructions []IntegrationFile `yaml:"instructions,omitempty" json:"instructions,omitempty" doc:"instruction files the tool loads"`
	// MCP is where the tool's MCP server map lives. `skill export --mcp`
	// registers the bashy server through the tool's OWN command when cli is
	// declared, and otherwise prints the entry for config/key; a tool's
	// config file is never rewritten blind (see pkg/skills integrate.go).
	MCP *IntegrationMCP `yaml:"mcp,omitempty" json:"mcp,omitempty" doc:"the tool's MCP server configuration (declared)"`
	// ShellEnv is the environment variable that makes the tool run its shell
	// commands through a given shell (CLAUDE_CODE_SHELL, GOOSE_SHELL, SHELL).
	ShellEnv string `yaml:"shell_env,omitempty" json:"shell_env,omitempty" doc:"env var naming the shell the tool runs commands with"`
}

// IntegrationSkills lists skill roots by scope.
type IntegrationSkills struct {
	User    []string `yaml:"user,omitempty" json:"user,omitempty" doc:"user-scope skill roots"`
	Project []string `yaml:"project,omitempty" json:"project,omitempty" doc:"project-scope skill roots, relative to the repo root"`
}

// IntegrationFile is one instruction file and its scope.
type IntegrationFile struct {
	File  string `yaml:"file" json:"file" doc:"instruction file path (user scope) or repo-relative path (project scope)"`
	Scope string `yaml:"scope,omitempty" json:"scope,omitempty" doc:"user (default) or project"`
}

// IntegrationMCP locates a tool's MCP server map.
type IntegrationMCP struct {
	Config string   `yaml:"config" json:"config" doc:"config file path"`
	Format string   `yaml:"format" json:"format" doc:"json, jsonc, json5, toml or yaml"`
	Key    string   `yaml:"key" json:"key" doc:"dotted path of the server map"`
	CLI    []string `yaml:"cli,omitempty" json:"cli,omitempty" doc:"the tool's own command that adds a server (preferred over editing the file)"`
	// Entry and Root carry a tool's schema extras for the printed entry:
	// Entry merges into the server entry, Root adds top-level keys.
	Entry map[string]any `yaml:"entry,omitempty" json:"entry,omitempty" doc:"extra fields the tool requires in each server entry"`
	Root  map[string]any `yaml:"root,omitempty" json:"root,omitempty" doc:"extra top-level keys the tool requires in the config file"`
}

// ReaderPrefs declares preferences for how an agent consumes command outputs
// and help, and what per-command default options are applied.
type ReaderPrefs struct {
	View        string                    `yaml:"view,omitempty" json:"view,omitempty" doc:"output shape (json, yaml, md, text)"`
	Help        string                    `yaml:"help,omitempty" json:"help,omitempty" doc:"help/instruction form (skill, script, mcp, classic)"`
	Defaults    map[string]map[string]any `yaml:"defaults,omitempty" json:"defaults,omitempty" doc:"glob defaults per command like PSDefaultParameterValues"`
	Dialect     string                    `yaml:"dialect,omitempty" json:"dialect,omitempty" doc:"command dialect (bash, pwsh, cmd)"`
	BudgetBytes int64                     `yaml:"budget_bytes,omitempty" json:"budget_bytes,omitempty" doc:"output-reduction budget in bytes"`
	Extra       map[string]any            `yaml:",inline" json:"-" doc:"additional underscore keys"`
}

// DutyRating is one duty's Glicko-2 rating: r ± RD over Events rated events.
type DutyRating struct {
	R      float64 `yaml:"r" json:"r" doc:"Glicko-2 rating"`
	RD     float64 `yaml:"rd" json:"rd" doc:"Glicko-2 rating deviation"`
	Events int     `yaml:"events,omitempty" json:"events,omitempty" doc:"rated events in this duty"`
}

// DutyRatings are an agent's three duty ratings. An absent duty is unrated.
type DutyRatings struct {
	Code   *DutyRating `yaml:"code,omitempty" json:"code,omitempty" doc:"coding duty rating"`
	Manage *DutyRating `yaml:"manage,omitempty" json:"manage,omitempty" doc:"sprint-management duty rating"`
	Judge  *DutyRating `yaml:"judge,omitempty" json:"judge,omitempty" doc:"judging duty rating"`
}

// Certificate records a passed certification suite. It is bound to the model
// it was earned on: a different model or model version voids it.
type Certificate struct {
	Name    string `yaml:"name" json:"name" doc:"certificate name (l1, l2, l3, steer, manager, review, judge, l5)"`
	Season  int    `yaml:"season" json:"season" doc:"season the certificate was earned"`
	Model   string `yaml:"model" json:"model" doc:"canonical model the certificate was earned on"`
	Version string `yaml:"version,omitempty" json:"version,omitempty" doc:"model version the certificate was earned on"`
}

// Seat is an agent-level peg: an operator seating or a provisional seat. It
// seeds the ladder, never overrides it — it expires after SeatSeasons unless
// the derived band confirms it.
type Seat struct {
	Band   int    `yaml:"band" json:"band" doc:"seated band"`
	Source string `yaml:"source" json:"source" doc:"seat kind: operator or provisional"`
	Season int    `yaml:"season,omitempty" json:"season,omitempty" doc:"season the seat was granted"`
}

// AgentLifecycle identifies the work that owns a disposable definition. Run
// numbers are queue-local; a sprint UUID is host-independent. Ledger records
// continue to name the agent after its definition has been archived.
type AgentLifecycle struct {
	WeaveQueue string `yaml:"weave_queue,omitempty" json:"weave_queue,omitempty" doc:"absolute owning weave queue directory"`
	RunID      int64  `yaml:"run_id,omitempty" json:"run_id,omitempty" doc:"run number within the owning queue"`
	SprintID   string `yaml:"sprint_id,omitempty" json:"sprint_id,omitempty" doc:"owning sprint UUID"`
}

// RecordLifecycle is shared by every registry kind. Lifecycle changes go
// through retire/unretire rather than the editable record schema.
// The name distinguishes it from Agent's existing task-owned Lifecycle field.
type RecordLifecycle struct {
	Retired *Retirement `yaml:"retired,omitempty" json:"retired,omitempty"`
}

type Retirement struct {
	At         string `yaml:"at" json:"at"`
	Reason     string `yaml:"reason,omitempty" json:"reason,omitempty"`
	ReplacedBy string `yaml:"replaced_by,omitempty" json:"replaced_by,omitempty"`
}

// CommandMatch is one generic input-support declaration. Path is an RFC 6901
// JSON pointer and Pattern is an RE2 expression matched against the pointed-to
// scalar. The vocabulary is deliberately open: websites, media types and
// future provider domains remain record data rather than core enums.
type CommandMatch struct {
	Path    string `yaml:"path" json:"path" doc:"RFC 6901 JSON pointer into the provider request"`
	Pattern string `yaml:"pattern" json:"pattern" doc:"RE2 expression the pointed-to scalar must match"`
}

// Check is one entry's verdict at this host's coordinate.
type Check struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	OK   bool   `json:"ok"`
	// Skipped marks an entry that was never a candidate — a harness we
	// recognize but do not drive, say. Not usable and not a failure: a
	// healthy host must not report an error for a tool it never intended
	// to launch.
	Skipped bool   `json:"skipped,omitempty"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail,omitempty"` // version, target id, launch argv
	// Warn carries something true but not disqualifying — an entry that
	// works yet is missing something a caller may be counting on. It never
	// affects OK: a warning that failed the check would just get silenced.
	Warn string `json:"warn,omitempty"`
}

// IsEmpty reports whether the preference set has no declared fields.
func (p ReaderPrefs) IsEmpty() bool {
	return p.View == "" &&
		p.Help == "" &&
		len(p.Defaults) == 0 &&
		p.Dialect == "" &&
		p.BudgetBytes == 0 &&
		len(p.Extra) == 0
}

// UnmarshalJSON unmarshals JSON into ReaderPrefs, preserving underscore keys
// and accepting either defaults or glob_defaults.
func (p *ReaderPrefs) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if p.Extra == nil {
		p.Extra = make(map[string]any)
	}
	for k, v := range raw {
		switch k {
		case "view":
			if err := json.Unmarshal(v, &p.View); err != nil {
				return err
			}
		case "help":
			if err := json.Unmarshal(v, &p.Help); err != nil {
				return err
			}
		case "dialect":
			if err := json.Unmarshal(v, &p.Dialect); err != nil {
				return err
			}
		case "budget_bytes":
			if err := json.Unmarshal(v, &p.BudgetBytes); err != nil {
				return err
			}
		case "defaults":
			if err := json.Unmarshal(v, &p.Defaults); err != nil {
				return err
			}
		case "glob_defaults":
			var gd map[string]map[string]any
			if err := json.Unmarshal(v, &gd); err != nil {
				return err
			}
			if p.Defaults == nil {
				p.Defaults = gd
			}
		default:
			var val any
			if err := json.Unmarshal(v, &val); err != nil {
				return err
			}
			p.Extra[k] = val
		}
	}
	return nil
}

// MarshalJSON marshals ReaderPrefs to JSON, including Extra underscore keys.
func (p ReaderPrefs) MarshalJSON() ([]byte, error) {
	m := make(map[string]any)
	for k, v := range p.Extra {
		m[k] = v
	}
	if p.View != "" {
		m["view"] = p.View
	}
	if p.Help != "" {
		m["help"] = p.Help
	}
	if len(p.Defaults) > 0 {
		m["defaults"] = p.Defaults
	}
	if p.Dialect != "" {
		m["dialect"] = p.Dialect
	}
	if p.BudgetBytes > 0 {
		m["budget_bytes"] = p.BudgetBytes
	}
	return json.Marshal(m)
}

// UnmarshalYAML unmarshals YAML into ReaderPrefs, supporting both defaults
// and glob_defaults.
func (p *ReaderPrefs) UnmarshalYAML(value *yaml.Node) error {
	type rawPrefs ReaderPrefs
	var raw rawPrefs
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*p = ReaderPrefs(raw)
	if p.Defaults == nil {
		var extra struct {
			GlobDefaults map[string]map[string]any `yaml:"glob_defaults"`
		}
		if err := value.Decode(&extra); err == nil && extra.GlobDefaults != nil {
			p.Defaults = extra.GlobDefaults
		}
	}
	return nil
}

// IsZero lets encoding/json's omitzero drop an undeclared prefs block, which
// omitempty cannot do for a struct with a custom MarshalJSON.
func (p ReaderPrefs) IsZero() bool { return p.IsEmpty() }

func (l RecordLifecycle) RegistryLifecycle() RecordLifecycle { return l }

func (l RecordLifecycle) IsRetired() bool { return l.Retired != nil }

// CheckRetired refuses new work without changing historical resolution.
func (l RecordLifecycle) CheckRetired(kind, name string) error {
	if l.Retired == nil {
		return nil
	}
	hint := ""
	if l.Retired.ReplacedBy != "" {
		hint = "; use " + l.Retired.ReplacedBy
	}
	return fmt.Errorf("%s %q retired%s", kind, name, hint)
}

// ValidPermission reports whether p is an agent permission mode.
func ValidPermission(p string) bool {
	switch p {
	case PermissionAuto, PermissionAsk, PermissionReview, PermissionDeny:
		return true
	default:
		return false
	}
}

// BindingFor selects the target for an inbound channel and peer. Peer-specific
// bindings win over channel bindings, which win over the global default. This
// is deliberately pure: OpenClaw and later channel adapters can use the same
// matching rule without importing transport code.
func BindingFor(bindings []AgentBinding, channel, sender string) (string, bool) {
	channel, sender = strings.TrimSpace(channel), strings.TrimSpace(sender)
	best, bestScore := "", -1
	for _, b := range bindings {
		if strings.TrimSpace(b.Agent) == "" {
			continue
		}
		bc, bs := strings.TrimSpace(b.Channel), strings.TrimSpace(b.Sender)
		score := -1
		switch {
		case bc == "" && bs == "":
			score = 0
		case bc == channel && bs == "":
			score = 1
		case bc == channel && bs == sender && sender != "":
			score = 2
		}
		if score > bestScore {
			best, bestScore = b.Agent, score
		}
	}
	return best, bestScore >= 0
}

// BindingFor returns the selected inbound route declared by this agent.
func (a Agent) BindingFor(channel, sender string) (string, bool) {
	return BindingFor(a.Bindings, channel, sender)
}

// toolWire is the permissive superset read off disk.
type toolWire struct {
	Tool `yaml:",inline"`

	// Legacy spellings. A parsed value folds into the canonical field only
	// when the canonical one is absent.
	Kit  string `yaml:"kit,omitempty"`
	Type string `yaml:"type,omitempty"`
}

// ParseTool reads a tool asset. name is the fallback identity when the
// document carries none (the file's own basename).
func ParseTool(name string, body []byte, src assetring.Source) (Tool, error) {
	var w toolWire
	if err := yaml.Unmarshal(body, &w); err != nil {
		return Tool{}, fmt.Errorf("fleet: tool %q: %w", name, err)
	}
	t := w.Tool
	if t.Name == "" {
		t.Name = w.Kit
	}
	if t.Name == "" {
		t.Name = name
	}
	if t.Kind == "" {
		t.Kind = w.Type
	}
	if src != nil {
		t.Ring = src.Ring()
	}
	// A present empty/null binary is an intentional clear in an overlay.
	// Only a missing declaration receives the name fallback.
	var fields map[string]any
	_ = yaml.Unmarshal(body, &fields)
	cli, _ := fields["cli"].(map[string]any)
	_, binarySpecified := cli["binary"]
	if t.CLI.Binary == "" && t.IsCLI() && !binarySpecified {
		t.CLI.Binary = t.Name
	}
	return t, nil
}

// ParseModel reads a model asset.
func ParseModel(name string, body []byte, src assetring.Source) (Model, error) {
	return ParseModelWithUsageValidation(name, body, src, nil)
}

func ParseModelWithUsageValidation(name string, body []byte, src assetring.Source, validate func([]UsageProbe) error) (Model, error) {
	var m Model
	if err := yaml.Unmarshal(body, &m); err != nil {
		return Model{}, fmt.Errorf("fleet: model %q: %w", name, err)
	}
	if m.Name == "" {
		m.Name = name
	}
	if validate != nil {
		if err := validate(m.Usage); err != nil {
			return Model{}, fmt.Errorf("fleet: model %q: %w", name, err)
		}
	}
	var fields map[string]any
	_ = yaml.Unmarshal(body, &fields)
	_, sourceSpecified := fields["source"]
	if m.Source == "" && !sourceSpecified {
		m.Source = ModelSourceCloud
	}
	if src != nil {
		m.Ring = src.Ring()
	}
	return m, nil
}

// ParseAgentFile reads an agent asset, which may declare several agents.
// A bare `Agent` document (no `agents:` list) is also accepted, so a
// hand-written single-agent file needs no envelope.
func ParseAgentFile(name string, body []byte, src assetring.Source) (AgentFile, error) {
	var f AgentFile
	if err := yaml.Unmarshal(body, &f); err != nil {
		return AgentFile{}, fmt.Errorf("fleet: agent %q: %w", name, err)
	}
	if len(f.Agents) == 0 {
		var a Agent
		if err := yaml.Unmarshal(body, &a); err != nil || (a.Tool == "" && a.Name == "") {
			return AgentFile{}, fmt.Errorf("fleet: agent %q: no agents declared", name)
		}
		f.Agents = []Agent{a}
	}
	for i := range f.Agents {
		if f.Agents[i].Name == "" {
			f.Agents[i].Name = name
		}
		if f.Agents[i].ID == "" {
			f.Agents[i].ID = f.Agents[i].Name
		}
		// Permission was added after agents had already been persisted. Missing
		// is therefore the historical, permissive behaviour rather than a new
		// invalid record.
		if f.Agents[i].Permission == "" {
			f.Agents[i].Permission = PermissionAuto
		}
		if !ValidPermission(f.Agents[i].Permission) {
			return AgentFile{}, fmt.Errorf("fleet: agent %q has invalid permission %q (want auto, ask, review, or deny)", f.Agents[i].Name, f.Agents[i].Permission)
		}
		if src != nil {
			f.Agents[i].Ring = src.Ring()
		}
	}
	return f, nil
}

// Marshal renders an entry as canonical YAML — the exact bytes an asset
// registry would serve as its Content blob. Emitting is always canonical:
// a legacy `kit:`/`type:` document rewrites to `name:`/`kind:` the first
// time it is saved.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type Snippet struct {
	Lang    string            `json:"lang,omitempty" yaml:"lang,omitempty" doc:"snippet language"`
	Body    string            `json:"body" yaml:"body" doc:"Bash# source code"`
	Effects []string          `json:"effects,omitempty" yaml:"effects,omitempty" doc:"declared effects"`
	Env     map[string]string `json:"env,omitempty" yaml:"env,omitempty" doc:"configuration credential references"`
	Timeout time.Duration     `json:"-" yaml:"-"`
}

type SnippetWire struct {
	Lang    string            `json:"lang,omitempty" yaml:"lang,omitempty"`
	Body    string            `json:"body" yaml:"body"`
	Effects []string          `json:"effects,omitempty" yaml:"effects,omitempty"`
	Env     map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	Timeout string            `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

func (s Snippet) IsShortForm() bool {
	return (s.Lang == "" || s.Lang == "bsh") && len(s.Effects) == 0 && len(s.Env) == 0 && s.Timeout == 0
}
func (s Snippet) Wire() SnippetWire {
	return SnippetWire{s.Lang, s.Body, s.Effects, s.Env, durationString(s.Timeout)}
}
func durationString(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return d.String()
}
func (s *Snippet) FromWire(w SnippetWire) error {
	d, err := time.ParseDuration(w.Timeout)
	if w.Timeout == "" {
		d, err = 0, nil
	}
	if err != nil {
		return fmt.Errorf("snippet timeout: %w", err)
	}
	*s = Snippet{w.Lang, w.Body, w.Effects, w.Env, d}
	return nil
}
func (s Snippet) MarshalJSON() ([]byte, error) {
	if s.IsShortForm() {
		return json.Marshal(s.Body)
	}
	return json.Marshal(s.Wire())
}
func (s *Snippet) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		var body string
		if err := json.Unmarshal(b, &body); err != nil {
			return err
		}
		*s = Snippet{Lang: "bsh", Body: body}
		return nil
	}
	var w SnippetWire
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	return s.FromWire(w)
}
func (s Snippet) MarshalYAML() (any, error) {
	if s.IsShortForm() {
		return s.Body, nil
	}
	return s.Wire(), nil
}
func (s *Snippet) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		var body string
		if err := n.Decode(&body); err != nil {
			return err
		}
		*s = Snippet{Lang: "bsh", Body: body}
		return nil
	}
	var w SnippetWire
	if err := n.Decode(&w); err != nil {
		return err
	}
	return s.FromWire(w)
}

// Verdict is what a terminal event says about the turn.
type Verdict string

const (
	// VerdictSucceeded — the tool reported success, in its own words.
	VerdictSucceeded Verdict = "succeeded"
	// VerdictUnverified — no success signal was found. NOT failure: the tool
	// may have failed, or may simply not say. Either way the caller still owes
	// a gate, which is the same conclusion the evidence invariant reaches.
	VerdictUnverified Verdict = "unverified"
)

// RecordExtensions preserves the optional APIs on the shared record types.
type RecordExtensions struct {
	ToolMissingHelpers   func(Tool) ([]string, string)
	ToolActive           func(t Tool) bool
	ModelActive          func(m Model) bool
	ProvidesRole         func(c Command, role string) bool
	AcceptsJSON          func(c Command, request any) (bool, string)
	UnverifiedManaged    func(m *ToolManaged) bool
	ValidateManaged      func(m *ToolManaged, tool string) error
	ServiceBuildCheck    func(t Tool) error
	ManagedOverride      func(t Tool, getenv func(string) string) (string, bool)
	ManagedBinaryPath    func(t Tool) (string, error)
	ManagedCached        func(t Tool) (string, bool)
	ValidateAdapter      func(a *ToolACPAdapter, tool string) error
	ValidateACPAdapter   func(t Tool) error
	AdapterPackageSpec   func(a ToolACPAdapter) string
	FailedEvent          func(t Tool, out []byte) (string, bool)
	FirstEventMatch      func(d EventsDone, out []byte) (string, bool)
	OutcomeDeclared      func(o EventsOutcome) bool
	ReadEventOutcome     func(o EventsOutcome, line []byte) Verdict
	EventDeclared        func(d EventsDone) bool
	MatchEvent           func(d EventsDone, line []byte) bool
	StreamsEvents        func(t Tool) bool
	EventsOnStdout       func(t Tool) bool
	ReaderGlobDefaults   func(p ReaderPrefs) map[string]map[string]any
	CloneReaderPrefs     func(p ReaderPrefs) ReaderPrefs
	MergeReaderPrefs     func(p ReaderPrefs, lower ReaderPrefs) ReaderPrefs
	ConservativeRating   func(d DutyRating) float64
	EstablishedRating    func(d DutyRating) bool
	LookupDutyRating     func(r *DutyRatings, name string) *DutyRating
	UsageRefreshDuration func(p UsageProbe) time.Duration
	IsOffers             func(t Tool) bool
	Integrated           func(t Tool) bool
	LookupToolCommand    func(t Tool, name string) (ToolCommand, bool)
	DeclaredCommandNames func(t Tool, mode string) []string
	ValidateCommands     func(t Tool) ([]error, []string)
	NeedsConfirmation    func(c ToolCommand) (bool, string)
	ValidateUsageSignals func(Tool) error
}

// RegisterRecordExtensions wires optional record behavior during package initialization.
func RegisterRecordExtensions(ext RecordExtensions) { extensions = ext }

var extensions RecordExtensions

func (t Tool) Active() bool {
	if f := extensions.ToolActive; f != nil {
		return f(t)
	}
	return false
}

func (m Model) Active() bool {
	if f := extensions.ModelActive; f != nil {
		return f(m)
	}
	return false
}

func (c Command) ProvidesRole(role string) bool {
	if f := extensions.ProvidesRole; f != nil {
		return f(c, role)
	}
	return false
}

func (c Command) AcceptsJSON(request any) (bool, string) {
	if f := extensions.AcceptsJSON; f != nil {
		return f(c, request)
	}
	return false, ""
}

func (m *ToolManaged) Unverified() bool {
	if f := extensions.UnverifiedManaged; f != nil {
		return f(m)
	}
	return false
}

func (m *ToolManaged) Validate(tool string) error {
	if f := extensions.ValidateManaged; f != nil {
		return f(m, tool)
	}
	return fmt.Errorf("fleet: managed validation is unavailable")
}

func (t Tool) ServiceBuildCheck() error {
	if f := extensions.ServiceBuildCheck; f != nil {
		return f(t)
	}
	return fmt.Errorf("fleet: service build validation is unavailable")
}

func (t Tool) ManagedOverride(getenv func(string) string) (string, bool) {
	if f := extensions.ManagedOverride; f != nil {
		return f(t, getenv)
	}
	return "", false
}

func (t Tool) ManagedBinaryPath() (string, error) {
	if f := extensions.ManagedBinaryPath; f != nil {
		return f(t)
	}
	return "", fmt.Errorf("fleet: managed binary path is unavailable")
}

func (t Tool) ManagedCached() (string, bool) {
	if f := extensions.ManagedCached; f != nil {
		return f(t)
	}
	return "", false
}

func (a *ToolACPAdapter) Validate(tool string) error {
	if f := extensions.ValidateAdapter; f != nil {
		return f(a, tool)
	}
	return fmt.Errorf("fleet: ACP adapter validation is unavailable")
}

func (t Tool) ValidateACPAdapter() error {
	if f := extensions.ValidateACPAdapter; f != nil {
		return f(t)
	}
	return nil
}

func (a ToolACPAdapter) PackageSpec() string {
	if f := extensions.AdapterPackageSpec; f != nil {
		return f(a)
	}
	return ""
}

func (t Tool) FailedEvent(out []byte) (string, bool) {
	if f := extensions.FailedEvent; f != nil {
		return f(t, out)
	}
	return "", false
}

func (d EventsDone) FirstMatch(out []byte) (string, bool) {
	if f := extensions.FirstEventMatch; f != nil {
		return f(d, out)
	}
	return "", false
}

func (o EventsOutcome) Declared() bool {
	if f := extensions.OutcomeDeclared; f != nil {
		return f(o)
	}
	return false
}

func (o EventsOutcome) Read(line []byte) Verdict {
	if f := extensions.ReadEventOutcome; f != nil {
		return f(o, line)
	}
	return VerdictUnverified
}

func (d EventsDone) Declared() bool {
	if f := extensions.EventDeclared; f != nil {
		return f(d)
	}
	return false
}

func (d EventsDone) Match(line []byte) bool {
	if f := extensions.MatchEvent; f != nil {
		return f(d, line)
	}
	return false
}

func (t Tool) StreamsEvents() bool {
	if f := extensions.StreamsEvents; f != nil {
		return f(t)
	}
	return false
}

func (t Tool) EventsOnStdout() bool {
	if f := extensions.EventsOnStdout; f != nil {
		return f(t)
	}
	return false
}

func (p ReaderPrefs) GlobDefaults() map[string]map[string]any {
	if f := extensions.ReaderGlobDefaults; f != nil {
		return f(p)
	}
	return p.Defaults
}

func (p ReaderPrefs) Clone() ReaderPrefs {
	if f := extensions.CloneReaderPrefs; f != nil {
		return f(p)
	}
	return p
}

func (p ReaderPrefs) Merge(lower ReaderPrefs) ReaderPrefs {
	if f := extensions.MergeReaderPrefs; f != nil {
		return f(p, lower)
	}
	return p
}

func (d DutyRating) Conservative() float64 {
	if f := extensions.ConservativeRating; f != nil {
		return f(d)
	}
	return 0
}

func (d DutyRating) Established() bool {
	if f := extensions.EstablishedRating; f != nil {
		return f(d)
	}
	return false
}

func (r *DutyRatings) Duty(name string) *DutyRating {
	if f := extensions.LookupDutyRating; f != nil {
		return f(r, name)
	}
	return nil
}

func (p UsageProbe) RefreshDuration() time.Duration {
	if f := extensions.UsageRefreshDuration; f != nil {
		return f(p)
	}
	return 0
}

func (t Tool) IsOffers() bool {
	if f := extensions.IsOffers; f != nil {
		return f(t)
	}
	return false
}

func (t Tool) Integrated() bool {
	if f := extensions.Integrated; f != nil {
		return f(t)
	}
	return false
}

func (t Tool) Command(name string) (ToolCommand, bool) {
	if f := extensions.LookupToolCommand; f != nil {
		return f(t, name)
	}
	return ToolCommand{}, false
}

func (t Tool) DeclaredCommandNames(mode string) []string {
	if f := extensions.DeclaredCommandNames; f != nil {
		return f(t, mode)
	}
	return nil
}

func (t Tool) ValidateCommands() ([]error, []string) {
	if f := extensions.ValidateCommands; f != nil {
		return f(t)
	}
	return nil, nil
}

func (c ToolCommand) NeedsConfirmation() (bool, string) {
	if f := extensions.NeedsConfirmation; f != nil {
		return f(c)
	}
	return false, ""
}

func (t Tool) ValidateUsageSignals() error {
	if f := extensions.ValidateUsageSignals; f != nil {
		return f(t)
	}
	return nil
}

const MaxBand = 5

func IsPathLike(s string) bool {
	return strings.ContainsRune(s, '/') || strings.ContainsRune(s, filepath.Separator)
}

// IsManaged reports whether the CLI declares a pinned managed install.
func (t Tool) IsManaged() bool { return t.CLI.Managed != nil }
