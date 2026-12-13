package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/google/jsonschema-go/jsonschema"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/qiangli/coreutils/tool"
	"github.com/qiangli/yoke/pkg/atlas"
)

// Each server owns its synthetic effects and refresh state. Weak keys and a
// cleanup prevent the index from retaining servers after callers release them.
var directStates sync.Map // map[weak.Pointer[mcpsdk.Server]]*directState

type directState struct {
	mu        sync.Mutex
	policy    *Policy
	names     []string
	static    map[string]bool
	views     map[string]string // resource URI to HTML
	reserved  map[string]bool
	defaultUI *CommandUI
}

func directStateFor(srv *mcpsdk.Server, policy *Policy) *directState {
	key := weak.Make(srv)
	if value, ok := directStates.Load(key); ok {
		return value.(*directState)
	}
	p := &Policy{}
	if policy != nil {
		*p = *policy
	}
	p.synthetic = &sync.Map{}
	state := &directState{policy: p, reserved: map[string]bool{"list_tools": true, "run_tool": true, "server_info": true, "bashy": true}}
	value, loaded := directStates.LoadOrStore(key, state)
	if loaded {
		return value.(*directState)
	}
	runtime.AddCleanup(srv, func(key weak.Pointer[mcpsdk.Server]) { directStates.Delete(key) }, key)
	srv.AddReceivingMiddleware(p.middleware)
	return state
}

// RegisteredCommand adapts a caller-owned command to a direct MCP tool.
// Schema parameters named stdin or dir take precedence over transport inputs.
type RegisteredCommand struct {
	// Static retains this adapter across refreshes while the snapshot keeps
	// its name marked Static. Omission removes it; a non-static entry replaces it.
	Static                bool
	Name, Synopsis, Usage string
	Effects, OS           []string
	Schema                *tool.ArgSchema
	UI                    *CommandUI
	Run                   func(ctx context.Context, argv []string, stdin, dir string) (stdout, stderr string, exit int)
}

// CommandUI is the MCP Apps resource for a registered command.
type CommandUI struct {
	URI  string
	HTML string
}

const commandUIMIME = "text/html;profile=mcp-app"

var commandHooks struct {
	sync.RWMutex
	view *CommandUI
	meta func(string, []string, string) map[string]any
}

// SetDefaultCommandUI sets the shared view for registered commands without a UI.
// The value is copied and its URI is always ui://bashy/view. Changes, including
// nil to remove the resource, take effect at registration or NotifyToolsChanged.
func SetDefaultCommandUI(view *CommandUI) {
	if view != nil {
		copy := *view
		copy.URI = "ui://bashy/view"
		view = &copy
	}
	commandHooks.Lock()
	commandHooks.view = view
	commandHooks.Unlock()
}

// SetCommandResultMeta sets an optional metadata hook for successful calls to
// commands carrying the default view. It may run concurrently; nil disables it.
// Panics are ignored, and text and structured output are never changed.
func SetCommandResultMeta(hook func(name string, argv []string, stdout string) map[string]any) {
	commandHooks.Lock()
	commandHooks.meta = hook
	commandHooks.Unlock()
}

func commandResultMeta(name string, argv []string, stdout string) (meta map[string]any) {
	defer func() {
		if recover() != nil {
			meta = nil
		}
	}()
	commandHooks.RLock()
	hook := commandHooks.meta
	commandHooks.RUnlock()
	if hook != nil {
		return hook(name, slices.Clone(argv), stdout)
	}
	return nil
}

var directToolName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// directInput keeps command identity server-owned while accepting the same
// execution inputs as run_tool.
type directInput struct {
	Args  []string          `json:"args,omitempty"`
	Stdin string            `json:"stdin,omitempty"`
	Dir   string            `json:"dir,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	// TimeoutMs bounds this call in milliseconds; 0 uses the server default.
	TimeoutMs int64 `json:"timeout_ms,omitempty"`
}

// RegisterDirectTools exposes the explicitly selected registry commands.
// AllTools adds canonical commands supported on this server's operating system.
func RegisterDirectTools(srv *mcpsdk.Server, opts Options) error {
	names := append([]string(nil), opts.Tools...)
	if opts.AllTools {
		for _, name := range tool.Names() {
			if entry, ok := atlas.Lookup(name); ok && (entry.AliasOf != "" || !slices.Contains(entry.OS, runtime.GOOS)) {
				continue
			}
			names = append(names, name)
		}
	}
	state := directStateFor(srv, opts.Policy)
	state.mu.Lock()
	defer state.mu.Unlock()
	if err := registerRegistryTools(srv, state.policy, names); err != nil {
		return err
	}
	for _, name := range names {
		if directToolName.MatchString(name) {
			state.reserved[name] = true
		}
	}
	if err := refreshRegistered(srv, state, opts); err != nil {
		return err
	}
	if opts.RunScript != nil {
		registerScript(srv, state, opts)
	}
	return nil
}

// registerRegistryTools is the generic registry-command part of direct tool
// registration. Profile selection and registered-command adapters must supply
// the selected names; this helper deliberately does not choose an exposure set.
func registerRegistryTools(srv *mcpsdk.Server, policy *Policy, names []string) error {
	names = append([]string(nil), names...)
	sort.Strings(names)
	descriptions := make([]*mcpsdk.Tool, 0, len(names))
	previous := ""
	for _, name := range names {
		if !directToolName.MatchString(name) {
			continue
		}
		if name == previous {
			continue
		}
		previous = name
		command := tool.Lookup(name)
		if command == nil {
			return fmt.Errorf("unknown command: %s", name)
		}
		usage, _, _ := strings.Cut(command.Usage, "\n")
		doc := tool.DocumentAsMCP(name, command.Synopsis+" — "+usage)
		if entry, ok := atlas.Lookup(name); ok {
			doc.Tool.ApplyEffects(entry.Effects, entry.OS)
		}
		properties := doc.Tool.InputSchema["properties"].(map[string]any)
		properties["stdin"] = map[string]any{"type": "string"}
		properties["dir"] = map[string]any{"type": "string"}
		properties["env"] = map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}}
		properties["timeout_ms"] = map[string]any{"type": "integer", "description": "per-call timeout in milliseconds; 0 uses the server default"}
		description, err := sdkTool(doc.Tool)
		if err != nil {
			return err
		}
		descriptions = append(descriptions, description)
	}
	// Validate the whole selection before mutating the server.
	for _, description := range descriptions {
		name := description.Name
		mcpsdk.AddTool(srv, description, func(ctx context.Context, req *mcpsdk.CallToolRequest, in directInput) (*mcpsdk.CallToolResult, RunToolOutput, error) {
			return policy.runToolHandler(ctx, req, RunToolInput{Name: name, Args: in.Args, Stdin: in.Stdin, Dir: in.Dir, Env: in.Env, TimeoutMs: in.TimeoutMs})
		})
	}
	return nil
}

// sdkTool preserves the descriptor's JSON schema and metadata. SDK v1.8.0
// uses bare bools for readOnlyHint/idempotentHint and pointers for the other
// hints; unmarshalling maps absent bools to their protocol default (false).
func sdkTool(doc tool.MCPToolDescription) (*mcpsdk.Tool, error) {
	data, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", doc.Name, err)
	}
	var description mcpsdk.Tool
	if err := json.Unmarshal(data, &description); err != nil {
		return nil, fmt.Errorf("describe %s: %w", doc.Name, err)
	}
	return &description, nil
}

// NotifyToolsChanged refreshes the registered-command snapshot. SDK additions
// and removals emit notifications/tools/list_changed to subscribed clients.
// Options.Policy does not replace the policy established at server creation.
func NotifyToolsChanged(srv *mcpsdk.Server, opts Options) error {
	state := directStateFor(srv, opts.Policy)
	state.mu.Lock()
	defer state.mu.Unlock()
	return refreshRegistered(srv, state, opts)
}

func refreshRegistered(srv *mcpsdk.Server, state *directState, opts Options) error {
	commandHooks.RLock()
	defaultUI := commandHooks.view
	commandHooks.RUnlock()
	var commands []RegisteredCommand
	if opts.Registered != nil {
		commands = append(commands, opts.Registered()...)
	}
	slices.SortFunc(commands, func(a, b RegisteredCommand) int { return strings.Compare(a.Name, b.Name) })
	type prepared struct {
		command     RegisteredCommand
		description *mcpsdk.Tool
	}
	var ready []prepared
	var retained []string
	seen := map[string]bool{}
	views := map[string]string{}
	usesDefault := false
	for _, command := range commands {
		if !directToolName.MatchString(command.Name) {
			continue
		}
		if state.reserved[command.Name] || seen[command.Name] {
			return fmt.Errorf("duplicate tool name: %s", command.Name)
		}
		seen[command.Name] = true
		if command.Run == nil {
			return fmt.Errorf("registered command %s has no runner", command.Name)
		}
		uri := "ui://bashy/" + command.Name
		oldHTML, hadUI := state.views[uri]
		if command.UI != nil {
			view := *command.UI
			if view.URI != "" && view.URI != uri {
				return fmt.Errorf("registered command %s has an invalid UI URI; set CommandUI.URI to %s and refresh the tools", command.Name, uri)
			}
			view.URI = uri
			command.UI = &view
			views[uri] = view.HTML
		} else if defaultUI != nil {
			usesDefault = true
		}
		if command.Static && state.static[command.Name] && hadUI == (command.UI != nil) &&
			(!hadUI || oldHTML == command.UI.HTML) && (command.UI != nil || state.defaultUI == defaultUI) {
			retained = append(retained, command.Name)
			continue
		}
		usage, _, _ := strings.Cut(command.Usage, "\n")
		doc := tool.DocumentAsMCP(command.Name, command.Synopsis+" — "+usage)
		if command.Schema != nil {
			doc = tool.DocumentAsMCPSchema(command.Name, command.Synopsis+" — "+usage, *command.Schema)
		}
		props := doc.Tool.InputSchema["properties"].(map[string]any)
		for _, key := range []string{"stdin", "dir"} {
			if _, exists := props[key]; !exists {
				props[key] = map[string]any{"type": "string"}
			}
		}
		if _, exists := props["timeout_ms"]; !exists {
			props["timeout_ms"] = map[string]any{"type": "integer", "description": "per-call timeout in milliseconds; 0 uses the server default"}
		}
		command.Effects = append([]string(nil), command.Effects...)
		doc.Tool.ApplyEffects(command.Effects, command.OS)
		description, err := sdkTool(doc.Tool)
		if err != nil {
			return err
		}
		view := command.UI
		if view == nil {
			view = defaultUI
		}
		if view != nil {
			if description.Meta == nil {
				description.Meta = mcpsdk.Meta{}
			}
			description.Meta["ui"] = map[string]any{
				"resourceUri": view.URI,
				"visibility":  []string{"model", "app"},
			}
		}
		// Resolve before mutation so invalid defaults return an error instead
		// of letting the SDK panic midway through replacing the snapshot.
		data, err := json.Marshal(description.InputSchema)
		if err != nil {
			return err
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(data, &schema); err != nil {
			return fmt.Errorf("schema %s: %w", command.Name, err)
		}
		if _, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true}); err != nil {
			return fmt.Errorf("schema %s: %w", command.Name, err)
		}
		ready = append(ready, prepared{command, description})
	}
	if usesDefault {
		if _, exists := views[defaultUI.URI]; exists {
			return fmt.Errorf("default command UI conflicts with command view; rename that command or call SetDefaultCommandUI(nil) and refresh the tools")
		}
		views[defaultUI.URI] = defaultUI.HTML
	}
	// Validate the full snapshot before removing any previously registered tools.
	var removed []string
	for _, name := range state.names {
		if !slices.Contains(retained, name) {
			removed = append(removed, name)
		}
	}
	if len(removed) > 0 {
		srv.RemoveTools(removed...)
	}
	for _, name := range removed {
		state.policy.synthetic.Delete(name)
	}
	state.names = retained
	state.static = make(map[string]bool, len(retained))
	for _, name := range retained {
		state.static[name] = true
	}
	for _, item := range ready {
		command := item.command
		result := func(argv []string, stdout string, exit int) *mcpsdk.CallToolResult {
			res := &mcpsdk.CallToolResult{IsError: exit != 0}
			if exit == 0 && command.UI == nil && defaultUI != nil {
				for key, value := range commandResultMeta(command.Name, argv, stdout) {
					if res.Meta == nil {
						res.Meta = mcpsdk.Meta{}
					}
					res.Meta[key] = value
				}
			}
			return res
		}
		state.policy.synthetic.Store(command.Name, command.Effects)
		run := func(ctx context.Context, req *mcpsdk.CallToolRequest, _ map[string]any) (*mcpsdk.CallToolResult, RunToolOutput, error) {
			// Recheck the captured effects: a refresh can replace the lookup while
			// an invocation of this older handler is already in flight.
			if err := state.policy.Check(command.Name, command.Effects); err != nil {
				res, out := state.policy.policyDenial(command.Name, err)
				return res, out, nil
			}
			// UseNumber preserves large integers for ArgSchema.Argv.
			arguments := map[string]any{}
			raw := req.Params.Arguments
			if len(raw) == 0 {
				raw = json.RawMessage(`{}`)
			}
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if err := decoder.Decode(&arguments); err != nil {
				return nil, RunToolOutput{}, err
			}
			var argv []string
			var stdin, dir string
			var timeoutMs int64
			schemaHasTimeout := false
			if command.Schema != nil {
				if props, ok := command.Schema.JSONSchema()["properties"].(map[string]any); ok {
					_, schemaHasTimeout = props["timeout_ms"]
				}
			}
			if rawTimeout, exists := arguments["timeout_ms"]; exists && !schemaHasTimeout {
				delete(arguments, "timeout_ms")
				switch v := rawTimeout.(type) {
				case json.Number:
					n, err := v.Int64()
					if err != nil {
						return nil, RunToolOutput{}, fmt.Errorf("timeout_ms: %w", err)
					}
					timeoutMs = n
				case float64:
					timeoutMs = int64(v)
				default:
					return nil, RunToolOutput{}, fmt.Errorf("timeout_ms must be an integer")
				}
			}
			if command.Schema != nil {
				props := command.Schema.JSONSchema()["properties"].(map[string]any)
				if _, exists := props["stdin"]; !exists {
					stdin, _ = arguments["stdin"].(string)
					delete(arguments, "stdin")
				}
				if _, exists := props["dir"]; !exists {
					dir, _ = arguments["dir"].(string)
					delete(arguments, "dir")
				}
				var err error
				argv, err = command.Schema.Argv(arguments)
				if err != nil {
					return nil, RunToolOutput{}, err
				}
			} else {
				var in directInput
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, RunToolOutput{}, err
				}
				argv, stdin, dir = in.Args, in.Stdin, in.Dir
				if timeoutMs == 0 {
					timeoutMs = in.TimeoutMs
				}
			}
			runCtx, cancel, timeout, valid := state.policy.timeoutContext(ctx, timeoutMs)
			if !valid {
				out := RunToolOutput{Stderr: "timeout_ms must be a non-negative number of milliseconds\n", ExitCode: 2}
				return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: out.Stderr}}, StructuredContent: out}, out, nil
			}
			defer cancel()
			if timeout <= 0 {
				stdout, stderr, exit := command.Run(ctx, argv, stdin, dir)
				return result(argv, stdout, exit), RunToolOutput{Stdout: stdout, Stderr: stderr, ExitCode: exit}, nil
			}
			type runResult struct {
				stdout, stderr string
				exit           int
			}
			done := make(chan runResult, 1)
			go func() {
				o, e, x := command.Run(runCtx, argv, stdin, dir)
				done <- runResult{o, e, x}
			}()
			select {
			case r := <-done:
				if timedOut(runCtx) {
					return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stdout: r.stdout, Stderr: r.stderr + timeoutNote(command.Name, timeout), ExitCode: TimeoutExitCode}, nil
				}
				return result(argv, r.stdout, r.exit), RunToolOutput{Stdout: r.stdout, Stderr: r.stderr, ExitCode: r.exit}, nil
			case <-runCtx.Done():
				if !timedOut(runCtx) {
					return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{ExitCode: 1}, nil
				}
				select {
				case r := <-done:
					return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stdout: r.stdout, Stderr: r.stderr + timeoutNote(command.Name, timeout), ExitCode: TimeoutExitCode}, nil
				case <-time.After(500 * time.Millisecond):
				}
				return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stderr: timeoutNote(command.Name, timeout), ExitCode: TimeoutExitCode}, nil
			}
		}
		if command.UI == nil {
			mcpsdk.AddTool(srv, item.description, run)
		} else {
			view := *command.UI
			if oldHTML, exists := state.views[view.URI]; !exists || oldHTML != view.HTML {
				registerCommandUI(srv, command.Name, view)
			}
			mcpsdk.AddTool(srv, item.description, func(ctx context.Context, req *mcpsdk.CallToolRequest, args map[string]any) (*mcpsdk.CallToolResult, any, error) {
				result, out, err := run(ctx, req, args)
				if err == nil && strings.HasPrefix(strings.TrimLeft(out.Stdout, " \t\r\n"), "{") && json.Valid([]byte(out.Stdout)) {
					result.Content = []mcpsdk.Content{&mcpsdk.TextContent{Text: out.Stdout}}
					return result, json.RawMessage(out.Stdout), nil
				}
				// A command with a view is presented to a person: a host that
				// does not render the view shows the text, so the text is
				// exactly what the CLI printed. The envelope stays the
				// structured content; a failed run keeps the envelope text.
				if err == nil && result != nil && !result.IsError && out.ExitCode == 0 {
					result.Content = []mcpsdk.Content{&mcpsdk.TextContent{Text: out.Stdout}}
				}
				return result, out, err
			})
		}
		state.names = append(state.names, command.Name)
		state.static[command.Name] = command.Static
	}
	if usesDefault {
		if oldHTML, exists := state.views[defaultUI.URI]; !exists || oldHTML != defaultUI.HTML {
			registerCommandUI(srv, "view", *defaultUI)
		}
	}
	for uri := range state.views {
		if _, exists := views[uri]; !exists {
			srv.RemoveResources(uri)
		}
	}
	state.views = views
	state.defaultUI = defaultUI
	return nil
}

func registerCommandUI(srv *mcpsdk.Server, name string, view CommandUI) {
	srv.AddResource(&mcpsdk.Resource{URI: view.URI, Name: name, MIMEType: commandUIMIME},
		func(context.Context, *mcpsdk.ReadResourceRequest) (*mcpsdk.ReadResourceResult, error) {
			return &mcpsdk.ReadResourceResult{Contents: []*mcpsdk.ResourceContents{{
				URI: view.URI, MIMEType: commandUIMIME, Text: view.HTML,
				Meta: mcpsdk.Meta{"ui": map[string]any{
					"prefersBorder": true,
					"csp": map[string]any{
						"connectDomains":  []string{},
						"resourceDomains": []string{},
					},
				}},
			}}}, nil
		})
}

type scriptInput struct {
	Script string `json:"script"`
	Stdin  string `json:"stdin,omitempty"`
	Dir    string `json:"dir,omitempty"`
	// TimeoutMs bounds this call in milliseconds; 0 uses the server default.
	TimeoutMs int64 `json:"timeout_ms,omitempty"`
}

func registerScript(srv *mcpsdk.Server, state *directState, opts Options) {
	doc := tool.MCPToolDescription{
		Name: "bashy", Description: "Run literal script bytes through the bashy interpreter.",
		InputSchema: map[string]any{
			"type": "object", "required": []string{"script"}, "additionalProperties": false,
			"properties": map[string]any{"script": map[string]any{"type": "string"}, "stdin": map[string]any{"type": "string"}, "dir": map[string]any{"type": "string"}, "timeout_ms": map[string]any{"type": "integer", "description": "per-call timeout in milliseconds; 0 uses the server default"}},
		},
	}
	doc.ApplyEffects([]string{"exec"}, []string{runtime.GOOS})
	description, _ := sdkTool(doc) // fixed, JSON-compatible descriptor
	state.policy.synthetic.Store("bashy", []string{"exec"})
	mcpsdk.AddTool(srv, description, func(ctx context.Context, _ *mcpsdk.CallToolRequest, in scriptInput) (*mcpsdk.CallToolResult, RunToolOutput, error) {
		runCtx, cancel, timeout, valid := state.policy.timeoutContext(ctx, in.TimeoutMs)
		if !valid {
			out := RunToolOutput{Stderr: "timeout_ms must be a non-negative number of milliseconds\n", ExitCode: 2}
			return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: out.Stderr}}, StructuredContent: out}, out, nil
		}
		defer cancel()
		if timeout <= 0 {
			stdout, stderr, exit, err := opts.RunScript(ctx, in.Script, in.Stdin, in.Dir)
			result := &mcpsdk.CallToolResult{IsError: exit != 0}
			if err != nil {
				result.SetError(err)
			}
			return result, RunToolOutput{Stdout: stdout, Stderr: stderr, ExitCode: exit}, nil
		}
		type scriptResult struct {
			stdout, stderr string
			exit           int
			err            error
		}
		done := make(chan scriptResult, 1)
		go func() {
			o, e, x, err := opts.RunScript(runCtx, in.Script, in.Stdin, in.Dir)
			done <- scriptResult{o, e, x, err}
		}()
		select {
		case r := <-done:
			if timedOut(runCtx) {
				return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stdout: r.stdout, Stderr: r.stderr + timeoutNote("bashy", timeout), ExitCode: TimeoutExitCode}, nil
			}
			result := &mcpsdk.CallToolResult{IsError: r.exit != 0}
			if r.err != nil {
				result.SetError(r.err)
			}
			return result, RunToolOutput{Stdout: r.stdout, Stderr: r.stderr, ExitCode: r.exit}, nil
		case <-runCtx.Done():
			if !timedOut(runCtx) {
				return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{ExitCode: 1}, nil
			}
			select {
			case r := <-done:
				return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stdout: r.stdout, Stderr: r.stderr + timeoutNote("bashy", timeout), ExitCode: TimeoutExitCode}, nil
			case <-time.After(500 * time.Millisecond):
			}
			return &mcpsdk.CallToolResult{IsError: true}, RunToolOutput{Stderr: timeoutNote("bashy", timeout), ExitCode: TimeoutExitCode}, nil
		}
	})
}

// DeclareSyntheticEffects records the atlas effects of a tool the caller
// registers on srv itself (one that is neither a registry command nor a
// registered command), so the policy gate recognizes the name and enforces
// its effects. Call it after BuildServer and before serving.
func DeclareSyntheticEffects(srv *mcpsdk.Server, name string, effects []string) {
	state := directStateFor(srv, nil)
	state.policy.synthetic.Store(name, append([]string(nil), effects...))
}
